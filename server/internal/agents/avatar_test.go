package agents

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const svgCircle = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><path d="M50 8a42 42 0 1 1 0 84a42 42 0 0 1 0-84z" fill="#FF309B"/></svg>`

func TestAvatarMergedFromFeedAndRasterized(t *testing.T) {
	svgURL := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(svgCircle))
	f := &fakeBridge{
		sessions: []AgentSession{{SessionKey: "agent:grok_bot:a:1"}, {SessionKey: "agent:grok_bot:a:2"}},
		avatars:  map[string]string{"agent:grok_bot:a:1": svgURL},
	}
	s := NewService(nil, nil, nil, testBridge{API: f})
	ctx := context.Background()
	list, err := s.Sessions(ctx, "", "")
	if err != nil || len(list) != 2 {
		t.Fatalf("list %v %v", list, err)
	}
	if !list[0].HasAvatar || len(list[0].AvatarVersion) != 12 || list[1].HasAvatar {
		t.Fatalf("avatar flags %+v %+v", list[0], list[1])
	}
	b, _ := json.Marshal(list[0])
	if bytes.Contains(b, []byte("data:")) || !bytes.Contains(b, []byte(`"hasAvatar":true`)) {
		t.Fatalf("list JSON leaks the URL or lacks the flag: %s", b)
	}
	a, err := s.Avatar(ctx, list[0].ID)
	if err != nil || a.ContentType != "image/png" || a.Version != list[0].AvatarVersion {
		t.Fatalf("avatar %v %v", a, err)
	}
	img, err := png.Decode(bytes.NewReader(a.Data))
	if err != nil {
		t.Fatal(err)
	}
	if r, _, _, al := img.At(64, 64).RGBA(); al == 0 || r>>8 != 0xFF {
		t.Fatalf("center pixel not the fill: r=%x a=%x", r>>8, al>>8)
	}
	if _, _, _, al := img.At(1, 1).RGBA(); al != 0 {
		t.Fatalf("corner should be transparent")
	}
	if _, err := s.Avatar(ctx, list[1].ID); HTTPStatus(err) != http.StatusNotFound {
		t.Fatalf("no avatar: %v", err)
	}
}

func TestDecodeAvatarJPEGDataURL(t *testing.T) {
	a, err := decodeAvatar(context.Background(), "data:image/jpeg;base64,"+base64.StdEncoding.EncodeToString([]byte{0xff, 0xd8, 0xff, 0xe0}))
	if err != nil || a.ContentType != "image/jpeg" || len(a.Data) != 4 {
		t.Fatalf("%v %v", a, err)
	}
	if _, err := decodeAvatar(context.Background(), "http://insecure/x.png"); err == nil {
		t.Fatal("plain http accepted")
	}
}

func TestDecodeAvatarRejectsActiveContentAndSniffsSafeRaster(t *testing.T) {
	ctx := context.Background()

	t.Run("rejects_xhtml_xml_data_url", func(t *testing.T) {
		raw := `data:image/xhtml+xml,<html xmlns="http://www.w3.org/1999/xhtml"><script>alert(1)</script></html>`
		if a, err := decodeAvatar(ctx, raw); err == nil {
			t.Fatalf("expected active image/xhtml+xml data URL to be rejected, got contentType=%q len=%d", a.ContentType, len(a.Data))
		}
	})

	t.Run("rejects_arbitrary_plus_xml_http_response", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/foo+xml")
			_, _ = w.Write([]byte(`<root xmlns="http://www.w3.org/1999/xhtml"><script>alert(1)</script></root>`))
		}))
		defer srv.Close()
		old := avatarHTTP
		avatarHTTP = srv.Client()
		defer func() { avatarHTTP = old }()

		if a, err := decodeAvatar(ctx, srv.URL+"/avatar"); err == nil {
			t.Fatalf("expected active image/foo+xml response to be rejected, got contentType=%q len=%d", a.ContentType, len(a.Data))
		}
	})

	t.Run("rejects_spoofed_png_with_html_payload", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte(`<html><script>alert(1)</script></html>`))
		}))
		defer srv.Close()
		old := avatarHTTP
		avatarHTTP = srv.Client()
		defer func() { avatarHTTP = old }()

		if a, err := decodeAvatar(ctx, srv.URL+"/avatar.png"); err == nil {
			t.Fatalf("expected spoofed image/png carrying HTML to be rejected, got contentType=%q len=%d", a.ContentType, len(a.Data))
		}
	})

	t.Run("rasterizes_svg_after_many_xml_comments", func(t *testing.T) {
		payload := strings.Repeat("<!-- pad -->", 20) + svgCircle
		raw := "data:image/x-svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(payload))
		a, err := decodeAvatar(ctx, raw)
		if err != nil {
			t.Fatalf("expected SVG after 20 XML comments to rasterize: %v", err)
		}
		if a.ContentType != "image/png" {
			t.Fatalf("contentType = %q, want image/png", a.ContentType)
		}
		if _, err := png.Decode(bytes.NewReader(a.Data)); err != nil {
			t.Fatalf("rasterized avatar is not valid PNG: %v", err)
		}
	})

	t.Run("rasterizes_svg_after_doctype_internal_subset", func(t *testing.T) {
		payload := `<!DOCTYPE svg [<!ENTITY x ">">]>` + svgCircle
		raw := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(payload))
		a, err := decodeAvatar(ctx, raw)
		if err != nil {
			t.Fatalf("expected SVG after DOCTYPE internal subset to rasterize: %v", err)
		}
		if a.ContentType != "image/png" {
			t.Fatalf("contentType = %q, want image/png", a.ContentType)
		}
		if _, err := png.Decode(bytes.NewReader(a.Data)); err != nil {
			t.Fatalf("rasterized avatar is not valid PNG: %v", err)
		}
	})

	t.Run("normalizes_untrusted_image_header_on_valid_png", func(t *testing.T) {
		var buf bytes.Buffer
		if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
			t.Fatalf("encode png: %v", err)
		}
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/xhtml+xml")
			_, _ = w.Write(buf.Bytes())
		}))
		defer srv.Close()
		old := avatarHTTP
		avatarHTTP = srv.Client()
		defer func() { avatarHTTP = old }()

		a, err := decodeAvatar(ctx, srv.URL+"/avatar")
		if err != nil {
			t.Fatalf("valid PNG with bogus header failed: %v", err)
		}
		if a.ContentType != "image/png" {
			t.Fatalf("contentType = %q, want sniffed image/png", a.ContentType)
		}
	})
}

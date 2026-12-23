package runtimepkg

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"pgregory.net/rapid"
)

// The same vector as integrations/runtime-sdk/test/loader.test.js: the loader and personad must hash alike.
func TestHashVector(t *testing.T) {
	got := Hash([]File{{Path: "b/c.js", Data: []byte("y")}, {Path: "a.js", Data: []byte("x")}})
	if want := "d6f3031b914b7e5243281ea484c24fc9ef36488a09bf7fe78df53a1101f06b8f"; got != want {
		t.Fatalf("hash %s, want %s", got, want)
	}
}

func TestValidPath(t *testing.T) {
	for p, ok := range map[string]bool{"dsh/lib/a.js": true, "a.js": true, "": false, "/etc/x": false, "../x.js": false,
		"a/../b.js": false, "a//b.js": false, "a\\b.js": false, "./a.js": false} {
		if ValidPath(p) != ok {
			t.Errorf("ValidPath(%q) = %v", p, !ok)
		}
	}
}

func TestLoadOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(OverrideEnv, dir)
	if p, err := Load("persona-dsh-runtime"); p != nil || err != nil {
		t.Fatalf("no package there: %v %v", p, err)
	}
	root := filepath.Join(dir, "persona-dsh-runtime")
	for path, data := range map[string]string{"dsh/lib/a.js": "x", "runtime-sdk/index.js": "y"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, path), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, err := Load("persona-dsh-runtime")
	if err != nil || p == nil {
		t.Fatalf("load: %v %v", p, err)
	}
	if len(p.Files) != 2 || p.Files[0].Path != "dsh/lib/a.js" || p.Hash != Hash(p.Files) {
		t.Fatalf("package %+v", p)
	}
	if _, err := Load("../x"); err == nil {
		t.Fatal("a bad name loaded")
	}
}

// The generator copies what the patterns say, and fails when one matches nothing.
func TestGenerate(t *testing.T) {
	src, out := t.TempDir(), t.TempDir()
	cmd := map[string]string{"dsh/package.json": "{}", "dsh/lib/a.js": "a", "dsh/lib/b.txt": "no", "runtime-sdk/package.json": "{}",
		"runtime-sdk/index.js": "i", "runtime-sdk/lib/r.js": "r", "dsh/test/t.js": "no",
		"pi/package.json": "{}", "pi/index.js": "x", "pi/companion.mjs": "c", "pi/lib/pi.js": "p", "pi/e2e/run.mjs": "no",
		"antigravity/package.json": "{}", "antigravity/companion.mjs": "c", "antigravity/desktop.mjs": "d", "antigravity/mcp-proxy.mjs": "m", "antigravity/media-guard.mjs": "g", "antigravity/delegation-harness.mjs": "h", "antigravity/lib/runtime.js": "a", "antigravity/install.mjs": "no", "antigravity/test/map.test.js": "no",
		"opencode/package.json": "{}", "opencode/index.js": "x", "opencode/companion.mjs": "c", "opencode/lib/companion.js": "o", "opencode/install.mjs": "no", "opencode/test/companion.test.js": "no",
		"kiro/package.json": "{}", "kiro/companion.mjs": "c", "kiro/lib/runtime.js": "k", "kiro/README.md": "no", "kiro/test/runtime.test.js": "no",
		"paseo/package.json": "{}", "paseo/bridge.mjs": "b", "paseo/lib/bridge.js": "l", "paseo/test/bridge.test.js": "no",
		"claude-code-plugin/.claude-plugin/plugin.json": "{}", "claude-code-plugin/hooks/hooks.json": "{}",
		"claude-code-plugin/hooks/register.ts": "r", "claude-code-plugin/hooks/register.test.ts": "no",
		"claude-code-plugin/test/fixture.json": "no", "claude-code-plugin/node_modules/x/index.js": "no",
		"claude-code-plugin/.gitignore": "no", "claude-code-plugin/README.md": "no", "claude-code-plugin/hooks/README.md": "read by a hook"}
	for path, data := range cmd {
		_ = os.MkdirAll(filepath.Join(src, filepath.Dir(path)), 0o755)
		if err := os.WriteFile(filepath.Join(src, path), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// What earlier runs left: a package's tree, a directory's archive and an archive of other files. README.md stays.
	for _, stale := range []string{"persona-dsh-runtime/dsh/lib/a.js", "dsh-0000000000000000.tar.gz", "packages-0000000000000000.tar.gz", "README.md"} {
		_ = os.MkdirAll(filepath.Join(out, filepath.Dir(stale)), 0o755)
		if err := os.WriteFile(filepath.Join(out, stale), []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, err := Generate(src, out)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, f := range files["persona-dsh-runtime"] {
		got = append(got, f.Path)
	}
	want := []string{"dsh/package.json", "dsh/lib/a.js", "runtime-sdk/package.json", "runtime-sdk/index.js", "runtime-sdk/lib/r.js"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("copied %v, want %v", got, want)
	}
	// One archive, with each file once. The stale files are gone.
	archives, _ := filepath.Glob(filepath.Join(out, "*"+archiveSuffix))
	if entries, _ := os.ReadDir(out); len(archives) != 1 || len(entries) != 3 || string(mustRead(t, filepath.Join(out, "README.md"))) != "old" {
		t.Fatalf("wrote %d archives, %d entries", len(archives), len(entries))
	}
	packed, err := readArchive(os.DirFS(out), filepath.Base(archives[0]))
	if err != nil {
		t.Fatal(err)
	}
	// Released programs find the archive by this form of its name inside a new program, or refuse to install it, and the
	// release's privacy scan compares the hash in it with the files it read (archiveSuffix).
	if name := filepath.Base(archives[0]); !regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*-[0-9a-f]{16}\.tar\.gz$`).MatchString(name) || name != "packages-"+Hash(packed)[:16]+".tar.gz" {
		t.Errorf("a released program or the privacy scan does not know the name %s", name)
	}
	again := t.TempDir()
	if _, err := Generate(src, again); err != nil {
		t.Fatal(err)
	}
	for _, name := range append(archives, filepath.Join(out, indexFile)) {
		name = filepath.Base(name)
		if !bytes.Equal(mustRead(t, filepath.Join(out, name)), mustRead(t, filepath.Join(again, name))) {
			t.Fatalf("%s differs between two runs", name)
		}
	}
	// Loading one package keeps its own files only.
	d := &dist{fsys: os.DirFS(out), root: "."}
	p, err := d.load("persona-dsh-runtime")
	if err != nil || p == nil || p.Hash != Hash(files["persona-dsh-runtime"]) || len(p.Files) != 5 {
		t.Fatalf("load: %+v %v", p, err)
	}
	got = got[:0]
	for _, f := range files["persona-pi-runtime"] {
		got = append(got, f.Path)
	}
	want = []string{"pi/package.json", "pi/index.js", "pi/companion.mjs", "pi/lib/pi.js", "runtime-sdk/package.json", "runtime-sdk/index.js", "runtime-sdk/lib/r.js"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pi copied %v, want %v", got, want)
	}
	got = got[:0]
	for _, f := range files["persona-antigravity-runtime"] {
		got = append(got, f.Path)
	}
	want = []string{"antigravity/package.json", "antigravity/companion.mjs", "antigravity/desktop.mjs", "antigravity/mcp-proxy.mjs", "antigravity/media-guard.mjs", "antigravity/delegation-harness.mjs", "antigravity/lib/runtime.js", "runtime-sdk/package.json", "runtime-sdk/index.js", "runtime-sdk/lib/r.js"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("antigravity copied %v, want %v", got, want)
	}
	got = got[:0]
	for _, f := range files["persona-opencode-runtime"] {
		got = append(got, f.Path)
	}
	want = []string{"opencode/package.json", "opencode/index.js", "opencode/companion.mjs", "opencode/lib/companion.js", "runtime-sdk/package.json", "runtime-sdk/index.js", "runtime-sdk/lib/r.js"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("opencode copied %v, want %v", got, want)
	}
	got = got[:0]
	for _, f := range files["persona-kiro-runtime"] {
		got = append(got, f.Path)
	}
	want = []string{"kiro/package.json", "kiro/companion.mjs", "kiro/lib/runtime.js", "runtime-sdk/package.json", "runtime-sdk/index.js", "runtime-sdk/lib/r.js"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("kiro copied %v, want %v", got, want)
	}
	got = got[:0]
	for _, f := range files["persona-paseo-runtime"] {
		got = append(got, f.Path)
	}
	want = []string{"paseo/package.json", "paseo/bridge.mjs", "paseo/lib/bridge.js", "runtime-sdk/package.json", "runtime-sdk/index.js", "runtime-sdk/lib/r.js"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("paseo copied %v, want %v", got, want)
	}
	// An asset's "/**" takes the directory's files, without its README, tests, dependencies and hidden files.
	got = got[:0]
	for _, f := range files[ClaudeCodePlugin] {
		got = append(got, f.Path)
	}
	if want = []string{"claude-code-plugin/.claude-plugin/plugin.json", "claude-code-plugin/hooks/README.md",
		"claude-code-plugin/hooks/hooks.json", "claude-code-plugin/hooks/register.ts"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("claude-code-plugin copied %v, want %v", got, want)
	}
	_ = os.Remove(filepath.Join(src, "runtime-sdk", "index.js"))
	if _, err := Generate(src, out); err == nil || !strings.Contains(err.Error(), "matches no file") {
		t.Fatalf("a missing file: %v", err)
	}
	_ = os.WriteFile(filepath.Join(src, "runtime-sdk", "index.js"), []byte("i"), 0o644)
	_ = os.RemoveAll(filepath.Join(src, "claude-code-plugin"))
	if _, err := Generate(src, out); err == nil || !strings.Contains(err.Error(), "matches no file") {
		t.Fatalf("a missing asset directory: %v", err)
	}
}

// The loader's list (integrations/runtime-sdk/lib/package.js) is this one: otherwise every hello looks like another
// version.
func TestPackagesMatchTheLoader(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "integrations", "runtime-sdk", "lib", "package.js"))
	if err != nil {
		t.Skipf("no integrations checkout beside server/: %v", err)
	}
	block := regexp.MustCompile(`(?s)export const PACKAGES = (?:addPackageAliases\()?\{(.*?)\n\}`).FindSubmatch(src)
	if block == nil {
		t.Fatal("PACKAGES not found in package.js")
	}
	js := map[string][]string{}
	for _, m := range regexp.MustCompile(`'([^']+)':\s*\[([^\]]*)\]`).FindAllSubmatch(block[1], -1) {
		var list []string
		for _, q := range regexp.MustCompile(`'([^']+)'`).FindAllSubmatch(m[2], -1) {
			list = append(list, string(q[1]))
		}
		js[string(m[1])] = list
	}
	if !reflect.DeepEqual(js, Packages) {
		t.Fatalf("package.js PACKAGES %v, runtimepkg.Packages %v", js, Packages)
	}
}

// generateIntegrations runs Generate on the packages as committed in integrations/ into a temporary directory.
func generateIntegrations(t *testing.T) (map[string][]File, string) {
	t.Helper()
	src := filepath.Join("..", "..", "..", "integrations")
	if _, err := os.Stat(filepath.Join(src, "runtime-sdk", "package.json")); err != nil {
		t.Skipf("no integrations checkout beside server/: %v", err)
	}
	out := t.TempDir()
	files, err := Generate(src, out)
	if err != nil {
		t.Fatal(err)
	}
	return files, out
}

// The packages as committed in integrations/: each unpacks with exactly the files and hash of its sources, and stays
// under MaxSize, the bound every package is offered and fetched within.
func TestGeneratedPackages(t *testing.T) {
	files, out := generateIntegrations(t)
	d := &dist{fsys: os.DirFS(out), root: "."}
	for name, want := range files {
		p, err := d.load(name)
		if err != nil || p == nil {
			t.Fatalf("%s: %v %v", name, p, err)
		}
		want = append([]File(nil), want...)
		sort.Slice(want, func(i, j int) bool { return want[i].Path < want[j].Path })
		if !reflect.DeepEqual(p.Files, want) || p.Hash != Hash(want) {
			t.Fatalf("%s: unpacked files or hash differ from integrations/", name)
		}
		if name == "persona-antigravity-runtime" {
			for _, path := range []string{"antigravity/lib/models.js", "antigravity/lib/provider.js"} {
				if !slices.ContainsFunc(p.Files, func(f File) bool { return f.Path == path }) {
					t.Errorf("%s: model discovery module %s is missing", name, path)
				}
			}
		}
		size := 0
		for _, f := range p.Files {
			size += len(f.Data)
		}
		if size > MaxSize {
			t.Fatalf("%s: %d files, %d bytes (MaxSize %d)", name, len(p.Files), size, MaxSize)
		}
	}
}

func sha256FileHex(t *testing.T, path string) string {
	t.Helper()
	sum := sha256.Sum256(mustRead(t, path))
	return hex.EncodeToString(sum[:])
}

// TestAntigravityBuildManifestSync verifies that integrations/antigravity sources and their compiled
// lib/*.js outputs match .build-manifest.json without requiring Node or npm in pure-Go test runs.
func TestAntigravityBuildManifestSync(t *testing.T) {
	integrationsDir := filepath.Join("..", "..", "..", "integrations")
	if _, err := os.Stat(filepath.Join(integrationsDir, "runtime-sdk", "package.json")); err != nil {
		t.Skipf("no integrations checkout beside server/: %v", err)
	}
	pkgRoot := filepath.Join(integrationsDir, "antigravity")
	manifestData, err := os.ReadFile(filepath.Join(pkgRoot, ".build-manifest.json"))
	if err != nil {
		t.Fatalf("read .build-manifest.json: %v", err)
	}
	var manifest struct {
		Version           int               `json:"version"`
		TSConfigSHA256    string            `json:"tsconfigSha256"`
		BuildScriptSHA256 string            `json:"buildScriptSha256"`
		TypeDeclarations  map[string]string `json:"typeDeclarations"`
		Files             map[string]struct {
			SrcSHA256 string `json:"srcSha256"`
			Out       string `json:"out"`
			OutSHA256 string `json:"outSha256"`
		} `json:"files"`
	}
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		t.Fatalf("parse .build-manifest.json: %v", err)
	}
	if manifest.Version != 1 {
		t.Fatalf("manifest version = %d, want 1", manifest.Version)
	}
	if manifest.TypeDeclarations == nil {
		t.Fatalf("missing typeDeclarations map in .build-manifest.json (run cd integrations/antigravity && npm run build)")
	}
	if got := sha256FileHex(t, filepath.Join(pkgRoot, "tsconfig.json")); got != manifest.TSConfigSHA256 {
		t.Fatalf("tsconfig.json hash mismatch: got %s, manifest %s (run cd integrations/antigravity && npm run build)", got, manifest.TSConfigSHA256)
	}
	if got := sha256FileHex(t, filepath.Join(pkgRoot, "scripts", "build.mjs")); got != manifest.BuildScriptSHA256 {
		t.Fatalf("scripts/build.mjs hash mismatch: got %s, manifest %s (run cd integrations/antigravity && npm run build)", got, manifest.BuildScriptSHA256)
	}

	srcRoot := filepath.Join(pkgRoot, "src")
	var sources []string
	var typeDecls []string
	err = filepath.WalkDir(srcRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcRoot, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".d.ts") {
			typeDecls = append(typeDecls, rel)
			return nil
		}
		if ext := filepath.Ext(d.Name()); ext != ".ts" && ext != ".js" {
			return nil
		}
		if strings.Contains(rel, "/") {
			t.Errorf("unsupported nested source src/%s (expected a file directly under src/)", rel)
			return nil
		}
		sources = append(sources, d.Name())
		return nil
	})
	if err != nil {
		t.Fatalf("walk src/: %v", err)
	}
	sort.Strings(sources)
	sort.Strings(typeDecls)

	seenDecls := make(map[string]bool, len(typeDecls))
	for _, rel := range typeDecls {
		declKey := "src/" + rel
		seenDecls[declKey] = true
		wantHash, ok := manifest.TypeDeclarations[declKey]
		if !ok {
			t.Errorf("%s is missing from .build-manifest.json typeDeclarations (run cd integrations/antigravity && npm run build)", declKey)
			continue
		}
		if got := sha256FileHex(t, filepath.Join(pkgRoot, filepath.FromSlash(declKey))); got != wantHash {
			t.Errorf("%s hash mismatch: modified after build (run cd integrations/antigravity && npm run build)", declKey)
		}
	}
	for key := range manifest.TypeDeclarations {
		if !seenDecls[key] {
			t.Errorf(".build-manifest.json typeDeclarations lists missing declaration %s", key)
		}
	}

	seenKeys := make(map[string]bool, len(sources))
	seenOutputs := make(map[string]bool, len(sources))
	for _, name := range sources {
		srcKey := "src/" + name
		seenKeys[srcKey] = true
		entry, ok := manifest.Files[srcKey]
		if !ok {
			t.Errorf("%s is missing from .build-manifest.json (run cd integrations/antigravity && npm run build)", srcKey)
			continue
		}
		wantOut := "lib/" + strings.TrimSuffix(name, filepath.Ext(name)) + ".js"
		if seenOutputs[wantOut] {
			t.Errorf("multiple sources build to %s", wantOut)
		}
		seenOutputs[wantOut] = true
		if entry.Out != wantOut {
			t.Errorf("%s maps to %q, want %q", srcKey, entry.Out, wantOut)
			continue
		}
		if got := sha256FileHex(t, filepath.Join(pkgRoot, filepath.FromSlash(srcKey))); got != entry.SrcSHA256 {
			t.Errorf("%s hash mismatch: modified after build (run cd integrations/antigravity && npm run build)", srcKey)
		}
		if got := sha256FileHex(t, filepath.Join(pkgRoot, filepath.FromSlash(entry.Out))); got != entry.OutSHA256 {
			t.Errorf("%s hash mismatch against .build-manifest.json (hand-edited or stale; run cd integrations/antigravity && npm run build)", entry.Out)
		}
	}
	for key := range manifest.Files {
		if !seenKeys[key] {
			t.Errorf(".build-manifest.json lists missing source %s", key)
		}
	}
}

// A package gets all of its directories back, so two packages cannot take different files under one directory.
func TestCombineRefusesTwoVersionsOfADirectory(t *testing.T) {
	sdk, own := File{Path: "runtime-sdk/index.js", Data: []byte("s")}, File{Path: "pi/index.js", Data: []byte("p")}
	other := File{Path: "dsh/index.js", Data: []byte("d")}
	files, dirs, err := combine(map[string][]File{"pi": {own, own, sdk}, "dsh": {other, sdk}}) // two patterns match pi/index.js
	if want := []File{other, sdk, own}; err != nil || !reflect.DeepEqual(files, want) ||
		!reflect.DeepEqual(dirs, map[string][]string{"dsh": {"dsh", "runtime-sdk"}, "pi": {"pi", "runtime-sdk"}}) {
		t.Fatalf("combined %v, %v, %v", files, dirs, err)
	}
	for name, theirs := range map[string][]File{
		"other content": {{Path: sdk.Path, Data: []byte("S")}}, "one more file": {sdk, {Path: "runtime-sdk/more.js"}}, "another file": {{Path: "runtime-sdk/main.js", Data: sdk.Data}},
	} {
		if _, _, err := combine(map[string][]File{"pi": {own, sdk}, "dsh": append([]File{other}, theirs...)}); err == nil || !strings.Contains(err.Error(), "runtime-sdk/") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An archive that is damaged, cut short, too large or of another kind is an error, never a package with other files.
func TestReadArchiveRefusesABadOne(t *testing.T) {
	good, err := pack([]File{{Path: "pi/a.js", Data: bytes.Repeat([]byte("let a = 1\n"), 400)}, {Path: "pi/b.js", Data: []byte("let b = 2\n")}})
	if err != nil {
		t.Fatal(err)
	}
	read := func(data []byte) ([]File, error) { return readArchive(fstest.MapFS{"p": {Data: data}}, "p") }
	if files, err := read(good); err != nil || len(files) != 2 || files[1].Path != "pi/b.js" {
		t.Fatalf("a good archive: %v, %d files", err, len(files))
	}
	pack := func(files ...File) []byte {
		data, err := pack(files)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	flipped := bytes.Clone(good)
	flipped[len(flipped)-1] ^= 1 // the checksum
	for name, data := range map[string][]byte{
		"empty": {}, "not zstd": []byte("not an archive at all"), "gzip": {0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 0xff},
		"another checksum": flipped, "something behind it": append(bytes.Clone(good), "tail"...),
		"over the limit":          pack(File{Path: "pi/big.js", Data: make([]byte, MaxSize+1)}),
		"over the limit together": pack(File{Path: "pi/a.js", Data: make([]byte, MaxSize/2+1)}, File{Path: "pi/b.js", Data: make([]byte, MaxSize/2+1)}),
		"a path outside":          pack(File{Path: "../a.js", Data: []byte("x")}),
		"a path twice":            pack(File{Path: "pi/a.js", Data: []byte("x")}, File{Path: "pi/a.js", Data: []byte("y")}),
	} {
		if files, err := read(data); err == nil {
			t.Errorf("%s: read %d files", name, len(files))
		}
	}
	for cut := range len(good) {
		if files, err := read(good[:cut]); err == nil {
			t.Fatalf("cut to %d of %d bytes: read %d files", cut, len(good), len(files))
		}
	}
}

// A package whose directory the archive does not hold is an error, never a package without those files.
func TestLoadNeedsEveryDirectory(t *testing.T) {
	data, err := pack([]File{{Path: "pi/a.js", Data: []byte("x")}, {Path: "pi-more/b.js", Data: []byte("y")}})
	if err != nil {
		t.Fatal(err)
	}
	const archive, other = "packages-0123456789abcdef.tar.gz", "other-0123456789abcdef.tar.gz"
	load := func(index string) (*Package, error) {
		return (&dist{fsys: fstest.MapFS{indexFile: {Data: []byte(index)}, archive: {Data: data}, "x/" + archive: {Data: data}}, root: "."}).load("pi")
	}
	if p, err := load(`{"` + archive + `":{"pi":["pi"]}}`); err != nil || len(p.Files) != 1 || p.Files[0].Path != "pi/a.js" {
		t.Fatalf("its own directory: %+v, %v", p, err)
	}
	for name, index := range map[string]string{
		"a directory the archive lacks": `{"` + archive + `":{"pi":["pi","runtime-sdk"]}}`,
		"an archive that is not there":  `{"` + other + `":{"pi":["pi"]}}`,
		"a package in two archives":     `{"` + archive + `":{"pi":["pi"]},"` + other + `":{"pi":["pi"]}}`,
		"a path as the archive's name":  `{"x/` + archive + `":{"pi":["pi"]}}`,
	} {
		if p, err := load(index); err == nil {
			t.Errorf("%s: loaded %+v", name, p)
		}
	}
	// What an older checkout left has another index: the error says what to do.
	if _, err := load(`{"pi":["pi-0123456789abcdef.tar.gz"]}`); err == nil || !strings.Contains(err.Error(), "go generate") {
		t.Errorf("an older checkout's index: %v", err)
	}
}

// Whatever the packages' files are, each package gets its own back, and the order they came in does not matter.
func TestPackProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		dirs := rapid.MapOfN(rapid.StringMatching(`[a-z]{1,3}(-[a-z])?`), rapid.MapOfN(rapid.StringMatching(`[a-z]{1,8}(/[a-z]{1,8}){0,2}\.js`),
			rapid.SliceOfN(rapid.Byte(), 0, 3000), 1, 4), 1, 5).Draw(t, "directories")
		names := slices.Sorted(maps.Keys(dirs))
		pkgs, reversed := map[string][]File{}, map[string][]File{}
		for i := range rapid.IntRange(1, 4).Draw(t, "packages") {
			var files []File
			for _, dir := range rapid.SliceOfNDistinct(rapid.SampledFrom(names), 1, len(names), rapid.ID).Draw(t, "takes") {
				for p, data := range dirs[dir] {
					files = append(files, File{Path: dir + "/" + p, Data: data})
				}
			}
			name := fmt.Sprintf("package-%d", i)
			pkgs[name], reversed[name] = files, slices.Clone(files)
			slices.Reverse(reversed[name])
		}
		files, index, err := combine(pkgs)
		if err != nil {
			t.Fatal(err)
		}
		data, err := pack(files)
		if err != nil {
			t.Fatal(err)
		}
		if files, _, err := combine(reversed); err != nil {
			t.Fatal(err)
		} else if again, err := pack(files); err != nil || !bytes.Equal(data, again) {
			t.Fatalf("another order gives another archive (%v)", err)
		}
		d := &dist{fsys: fstest.MapFS{"p": {Data: data}}, root: "."}
		for name, want := range pkgs {
			got, err := d.unpack(name, "p", index[name])
			if err != nil || len(got.Files) != len(want) || got.Hash != Hash(want) {
				t.Fatalf("%s: unpacked %v of %d files: %v", name, got, len(want), err)
			}
		}
	})
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestDistEmbeddedNames(t *testing.T) {
	t.Run("empty dist returns nil", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("Generated\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		d := &dist{fsys: os.DirFS(dir), root: "."}
		if got := d.embeddedNames(); got != nil {
			t.Fatalf("empty dist embeddedNames() = %v, want nil", got)
		}
	})

	t.Run("a package without directories is not listed", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, indexFile), []byte(`{"packages-0123456789abcdef.tar.gz":{"persona-antigravity-runtime":[]}}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		d := &dist{fsys: os.DirFS(dir), root: "."}
		if got := d.embeddedNames(); got != nil {
			t.Fatalf("embeddedNames() = %v, want nil", got)
		}
	})

	t.Run("populated dist returns sorted package names without unpacking", func(t *testing.T) {
		dir := t.TempDir()
		index := `{"packages-0123456789abcdef.tar.gz":{"persona-pi-runtime":["pi"],"persona-antigravity-runtime":["antigravity"]}}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, indexFile), []byte(index), 0o644); err != nil {
			t.Fatal(err)
		}
		d := &dist{fsys: os.DirFS(dir), root: "."}
		got := d.embeddedNames()
		want := []string{"persona-antigravity-runtime", "persona-pi-runtime"}
		if !slices.Equal(got, want) {
			t.Fatalf("embeddedNames() = %v, want %v", got, want)
		}
	})
}

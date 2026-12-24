package decisioncard

import (
	"strings"
	"testing"
	"time"
)

// The wording contracts of the owner's cards, as whole sentences in the three languages. A caller renders every case
// with its own card code and its own constants, so the sentences are kept in one place and still checked against the
// real card.

// Origins are the caller's values for who started a task, as its brief freezes them.
type Origins struct{ Assistant, Leader, Routine, Hub, Owner, Unknown string }

// Background is one card background to render.
type Background struct {
	Lang    string    // en, zh-Hans or ja
	By      string    // who started the task, one of the caller's Origins
	At      time.Time // when it was started, in the main conversation
	Message string    // the owner's message; empty when someone else started it
	Stands  string    // how the task stands now
}

// AssertBackgroundNamesOrigins checks that a card's background names the origin frozen in the brief instead of calling
// every non-owner origin the assistant, and that the owner-message and unknown-origin sentences, the date, the place
// and the current standing stay byte for byte.
func AssertBackgroundNamesOrigins(t *testing.T, by Origins, background func(Background) string) {
	t.Helper()
	at := time.Date(2026, 11, 7, 9, 30, 0, 0, time.UTC)
	origins := []struct {
		by, en, zhHans, ja string
	}{
		{by.Assistant, "the assistant", "助理", "アシスタント"},          // i18n-ignore: the card's own words
		{by.Leader, "a leader conversation", "负责人对话", "リーダーの会話"}, // i18n-ignore: the card's own words
		{by.Routine, "a routine", "例行任务", "定期タスク"},               // i18n-ignore: the card's own words
		{by.Hub, "Persona itself", "Persona ", "Persona "},
	}
	langs := []struct {
		name          string
		originPhrase  string
		assistantWant string
		ownerWant     string
	}{
		{"en", "the assistant", "Started by the assistant on 2026-11-07, in the main conversation · Now: Closeout approved",
			"From the main conversation, 2026-11-07: “Prepare the release” · Now: Closeout approved"},
		{"zh-Hans", "助理", "助理于 2026-11-07 在主对话发起 · 现状：Closeout approved", // i18n-ignore: the card's own words
			"来自主对话，2026-11-07：「Prepare the release」 · 现状：Closeout approved"},
		{"ja", "アシスタント", "アシスタントが 2026-11-07 にメインの会話で開始 · 現状：Closeout approved", // i18n-ignore: the card's own words
			"メインの会話より、2026-11-07：「Prepare the release」 · 現状：Closeout approved"},
	}
	for _, lang := range langs {
		t.Run(lang.name, func(t *testing.T) {
			for _, origin := range origins {
				t.Run(origin.by, func(t *testing.T) {
					phrase := origin.en
					switch lang.name {
					case "zh-Hans":
						phrase = origin.zhHans
					case "ja":
						phrase = origin.ja
					}
					want := strings.Replace(lang.assistantWant, lang.originPhrase, phrase, 1)
					if got := background(Background{Lang: lang.name, By: origin.by, At: at, Stands: "Closeout approved"}); got != want {
						t.Errorf("background %q, want %q", got, want)
					}
				})
			}
			owner := Background{Lang: lang.name, By: by.Owner, At: at, Message: "Prepare the release", Stands: "Closeout approved"}
			if got := background(owner); got != lang.ownerWant {
				t.Errorf("owner background changed: %q, want %q", got, lang.ownerWant)
			}
			unknown := Background{Lang: lang.name, By: by.Unknown, At: at, Stands: "Closeout approved"}
			if got := background(unknown); got != lang.assistantWant {
				t.Errorf("unknown-origin fallback changed: %q, want %q", got, lang.assistantWant)
			}
		})
	}
}

// Deliveries are the caller's values for how far a task's work went out, and for a conclusion that is done.
type Deliveries struct{ Live, PR, Merged, Off, None, Done string }

// Delivery is a task's effective delivery state; a verdict rendered with a nil *Delivery has none recorded.
type Delivery struct{ State, Gate string }

// Ask is the ask a verdict line is rendered for: the zero value is a verification ask.
type Ask struct {
	Conclusion      bool
	Outcome, Reason string
}

// AssertVerdictFollowsDelivery checks that a verification ask's verdict line reflects the task's effective delivery
// state in every language (only live says deployed, a held state names its gate, none and missing stay neutral), and
// that a conclusion keeps its own reason whatever the delivery state.
func AssertVerdictFollowsDelivery(t *testing.T, is Deliveries, verdict func(lang string, ask Ask, delivery *Delivery) string) {
	t.Helper()
	for _, tc := range []struct {
		name     string
		lang     string
		delivery *Delivery
		want     string
	}{
		{"zh live", "zh-Hans", &Delivery{State: is.Live}, "✅ 做完了：已部署，按下面验收"},                                         // i18n-ignore: the card's own words
		{"zh pr", "zh-Hans", &Delivery{State: is.PR}, "✅ 做完了：停在 PR，未部署，按下面验收"},                                       // i18n-ignore: the card's own words
		{"zh merged", "zh-Hans", &Delivery{State: is.Merged}, "✅ 做完了：已合未部署，按下面验收"},                                   // i18n-ignore: the card's own words
		{"zh off", "zh-Hans", &Delivery{State: is.Off, Gate: "Feature disabled by default"}, "✅ 做完了：已部署但默认关着，按下面验收"}, // i18n-ignore: the card's own words
		{"zh none", "zh-Hans", &Delivery{State: is.None}, "✅ 做完了：请验收结果"},                                             // i18n-ignore: the card's own words
		{"zh nil", "zh-Hans", nil, "✅ 做完了：请验收结果"},                                                                    // i18n-ignore: the card's own words
		{"en live", "en", &Delivery{State: is.Live}, "✅ Done: deployed, check it below"},
		{"en pr", "en", &Delivery{State: is.PR}, "✅ Done: PR open, not deployed yet; check it below"},
		{"en merged", "en", &Delivery{State: is.Merged}, "✅ Done: merged, not deployed yet; check it below"},
		{"en off", "en", &Delivery{State: is.Off, Gate: "Feature disabled by default"}, "✅ Done: deployed, off by default; check it below"},
		{"en none", "en", &Delivery{State: is.None}, "✅ Done: please verify the result below"},
		{"en nil", "en", nil, "✅ Done: please verify the result below"},
		{"ja live", "ja", &Delivery{State: is.Live}, "✅ 完了：デプロイ済み。下の手順で確認してください"},                                          // i18n-ignore: the card's own words
		{"ja pr", "ja", &Delivery{State: is.PR}, "✅ 完了：PR で停止中・未デプロイ。下の手順で確認してください"},                                       // i18n-ignore: the card's own words
		{"ja merged", "ja", &Delivery{State: is.Merged}, "✅ 完了：マージ済み・未デプロイ。下の手順で確認してください"},                                 // i18n-ignore: the card's own words
		{"ja off", "ja", &Delivery{State: is.Off, Gate: "Feature disabled by default"}, "✅ 完了：デプロイ済み・既定でオフ。下の手順で確認してください"}, // i18n-ignore: the card's own words
		{"ja none", "ja", &Delivery{State: is.None}, "✅ 完了：結果を確認してください"},                                                   // i18n-ignore: the card's own words
		{"ja nil", "ja", nil, "✅ 完了：結果を確認してください"},                                                                          // i18n-ignore: the card's own words
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := verdict(tc.lang, Ask{}, tc.delivery); got != tc.want {
				t.Fatalf("verdict(%q, %+v) = %q, want %q", tc.lang, tc.delivery, got, tc.want)
			}
		})
	}
	// A conclusion keeps its own reason regardless of delivery state.
	concl := Ask{Conclusion: true, Outcome: is.Done, Reason: "已完成方案"}                        // i18n-ignore: a conclusion's reason
	if got := verdict("zh-Hans", concl, &Delivery{State: is.Merged}); got != "✅ 做完了：已完成方案" { // i18n-ignore: the card's own words
		t.Fatalf("conclusion verdict = %q", got)
	}
}

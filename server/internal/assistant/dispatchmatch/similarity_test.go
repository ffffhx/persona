package dispatchmatch

import (
	"encoding/json"
	"testing"
)

func TestVerifySimilarityMatchRequiresGroundedEvidence(t *testing.T) {
	candidates := []SimilarityCandidate{NewSimilarityCandidate("first", "Fix the landscape crash on login", "")}
	for _, tt := range []struct {
		name             string
		choice           int
		proposedEvidence string
		existingEvidence string
		matched          bool
	}{
		{"grounded", 1, "landscape login crash", "landscape crash on login", true},
		{"weak", 0, "", "", false},
		{"out of range", 2, "landscape login crash", "landscape crash on login", false},
		{"invented", 1, "unrelated work", "landscape crash on login", false},
		{"too short", 1, "the", "the", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id, found := VerifySimilarityMatch("Reproduce the landscape login crash", candidates, tt.choice, tt.proposedEvidence, tt.existingEvidence)
			if found != tt.matched || found && id != "first" {
				t.Fatalf("got %q, found=%t, want matched=%t", id, found, tt.matched)
			}
		})
	}
}

func TestMarshalSimilarityInputNumbersCandidates(t *testing.T) {
	raw := MarshalSimilarityInput("Reproduce login crash", []SimilarityCandidate{
		NewSimilarityCandidate("first", "Fix login crash", "rotated phone"),
		NewSimilarityCandidate("second", "Billing cleanup", ""),
	})
	var got struct {
		Proposed   string             `json:"proposed"`
		Candidates []similarityChoice `json:"candidates"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Proposed != "Reproduce login crash" || len(got.Candidates) != 2 ||
		got.Candidates[0].Number != 1 || got.Candidates[0].Text != "Fix login crash\nrotated phone" ||
		got.Candidates[1].Number != 2 || got.Candidates[1].Text != "Billing cleanup\n" {
		t.Fatalf("unexpected payload: %+v", got)
	}
}

func TestRankSimilarityCandidatesFiltersGenericCrossRepoDisjointAndClosedNoise(t *testing.T) {
	t.Run("generic engineering stopwords alone do not match", func(t *testing.T) {
		items := []SimilarityCandidate{
			NewSimilarityCandidate("en", "Fix the script build bug", "Verify test files and update error handling"),
			// i18n-ignore: test data verifying generic Chinese stopword filtering
			NewSimilarityCandidate("zh", "修复脚本报错问题", "排查文件配置并补充测试验证"),
		}
		if got := RankSimilarityCandidatesForProposal(SimilarityProposal{Subject: "Fix the script issue", Body: "Check error files and run tests"}, items); len(got) != 0 {
			t.Fatalf("generic English stopwords matched: %+v", got)
		}
		// i18n-ignore: test data verifying generic Chinese stopword filtering
		if got := RankSimilarityCandidatesForProposal(SimilarityProposal{Subject: "排查脚本异常问题", Body: "修复文件逻辑并更新测试"}, items); len(got) != 0 {
			t.Fatalf("generic Chinese stopwords matched: %+v", got)
		}
	})

	t.Run("distinct resolved git repositories are filtered out", func(t *testing.T) {
		cand := NewSimilarityCandidate("other-repo", "Fix checkout payment retry", "").
			WithScope("/repos/service-b", "repo:/repos/service-b", false, true)
		got := RankSimilarityCandidatesForProposal(SimilarityProposal{
			Subject: "Fix checkout payment retry",
			Repo:    "/repos/service-a",
		}, []SimilarityCandidate{cand})
		if len(got) != 0 {
			t.Fatalf("cross-repo candidate was not filtered out: %+v", got)
		}
		sameRepo := cand.WithScope("/repos/service-a", "repo:/repos/service-a", true, true)
		got = RankSimilarityCandidatesForProposal(SimilarityProposal{
			Subject: "Fix checkout payment retry",
			Repo:    "/repos/service-a",
		}, []SimilarityCandidate{sameRepo})
		if len(got) != 1 || got[0].id != "other-repo" {
			t.Fatalf("same-repo genuine duplicate was dropped: %+v", got)
		}
	})

	t.Run("disjoint explicit target script paths avoid false overlap", func(t *testing.T) {
		cand := NewSimilarityCandidate("script-a", "Update telemetry exporter scripts/export_metrics.py", "Normalize csv columns")
		got := RankSimilarityCandidatesForProposal(SimilarityProposal{
			Subject: "Update telemetry importer scripts/import_events.py",
			Body:    "Parse json rows in scripts/import_events.py",
		}, []SimilarityCandidate{cand})
		if len(got) != 0 {
			t.Fatalf("disjoint target script matched: %+v", got)
		}
	})

	t.Run("incidental prompt mention does not match unrelated title/goal", func(t *testing.T) {
		cand := NewSimilarityCandidate("cache", "Fix distributed cache invalidation", "Evict stale redis keys")
		got := RankSimilarityCandidatesForProposal(SimilarityProposal{
			Subject: "Add invoice PDF export",
			Body:    "Do not touch the distributed cache invalidation code from the earlier task.",
		}, []SimilarityCandidate{cand})
		if len(got) != 0 {
			t.Fatalf("incidental prompt mention matched unrelated task: %+v", got)
		}
	})

	t.Run("closed candidates require same concrete workspace and higher subject confidence", func(t *testing.T) {
		closedDiffDir := NewSimilarityCandidate("closed-diff", "Extend the chart comparison", "").
			WithScope("", "cwd:/code/other", false, true).
			WithClosed(true)
		if got := RankSimilarityCandidatesForProposal(SimilarityProposal{
			Subject: "Add the next chart comparison",
		}, []SimilarityCandidate{closedDiffDir}); len(got) != 0 {
			t.Fatalf("closed candidate in different directory matched: %+v", got)
		}

		closedLoose := NewSimilarityCandidate("closed-loose", "Fix landscape login crash on rotated phone", "").
			WithScope("", "cwd:/code/app", true, true).
			WithClosed(true)
		if got := RankSimilarityCandidatesForProposal(SimilarityProposal{
			Subject: "Add login rate limiter telemetry counters",
		}, []SimilarityCandidate{closedLoose}); len(got) != 0 {
			t.Fatalf("closed candidate with loose single-keyword overlap matched: %+v", got)
		}

		closedDirect := NewSimilarityCandidate("closed-direct", "Extend the chart comparison", "").
			WithScope("", "cwd:/code/app", true, true).
			WithClosed(true)
		if got := RankSimilarityCandidatesForProposal(SimilarityProposal{
			Subject: "Add the next chart comparison",
		}, []SimilarityCandidate{closedDirect}); len(got) != 1 || got[0].id != "closed-direct" {
			t.Fatalf("genuine closed duplicate was missed: %+v", got)
		}
	})
}

func TestVerifySimilarityMatchRejectsGenericAndIncidentalQuotes(t *testing.T) {
	cand := NewSimilarityCandidate("c1", "Fix the cache invalidation bug", "")
	if _, ok := VerifySimilarityMatch("Fix the cache bug", []SimilarityCandidate{cand}, 1, "Fix the", "Fix the"); ok {
		t.Fatal("accepted generic stopword-only quote")
	}
	prop := SimilarityProposal{
		Subject: "Add invoice PDF export",
		Body:    "Keep this separate from cache invalidation.",
	}
	if _, ok := VerifySimilarityMatchForProposal(prop, []SimilarityCandidate{cand}, 1, "cache invalidation", "cache invalidation"); ok {
		t.Fatal("accepted incidental prompt-only quote unrelated to proposed title/goal")
	}
}

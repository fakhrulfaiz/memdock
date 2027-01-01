package bench_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/fakhrulfaiz/memdock/internal/bench"
)

func TestRunDatasetLoCoMoAndLongMemEval(t *testing.T) {
	ctx := context.Background()

	// 1. LoCoMo format fixture
	locomoPath := filepath.Join(t.TempDir(), "locomo10.json")
	locomoJSON := `[
	  {
	    "sample_id": "conv-1",
	    "conversation": {
	      "session_1": [
	        {"speaker": "Alice", "dia_id": "D1:1", "text": "I just started learning pottery on weekends"},
	        {"speaker": "Bob", "dia_id": "D1:2", "text": "That sounds relaxing!"}
	      ]
	    },
	    "qa": [
	      {"question": "What hobby did Alice start on weekends?", "answer": "pottery", "evidence": ["D1:1"], "category": 1},
	      {"question": "What planet did Zorg visit?", "answer": null, "evidence": [], "category": 5}
	    ]
	  }
	]`
	_ = os.WriteFile(locomoPath, []byte(locomoJSON), 0o644)

	rep1, err := bench.RunDataset(ctx, t.TempDir(), locomoPath, 0)
	if err != nil {
		t.Fatalf("RunDataset LoCoMo: %v", err)
	}
	if rep1.Format != "locomo" || rep1.Passed != 2 || rep1.RecallAt1 < 1.0 || rep1.Abstention < 1.0 {
		t.Fatalf("unexpected LoCoMo report: %+v", rep1)
	}

	// 2. LongMemEval format fixture
	lmePath := filepath.Join(t.TempDir(), "longmemeval_s.json")
	lmeJSON := `[
	  {
	    "question_id": "q1",
	    "question_type": "single-session-user",
	    "question": "Which Go SQLite driver does the project use?",
	    "answer": "modernc.org/sqlite",
	    "haystack_session_ids": ["s0", "s1"],
	    "answer_session_ids": ["s1"],
	    "haystack_sessions": [
	      [{"role": "user", "content": "Today I drank iced coffee"}],
	      [{"role": "user", "content": "We picked modernc.org/sqlite so CGO_ENABLED=0 works cleanly"}]
	    ]
	  }
	]`
	_ = os.WriteFile(lmePath, []byte(lmeJSON), 0o644)

	rep2, err := bench.RunDataset(ctx, t.TempDir(), lmePath, 0)
	if err != nil {
		t.Fatalf("RunDataset LongMemEval: %v", err)
	}
	if rep2.Format != "longmemeval" || rep2.Passed != 1 || rep2.RecallAt1 < 1.0 {
		t.Fatalf("unexpected LongMemEval report: %+v", rep2)
	}
}

package bench_test

import (
	"context"
	"testing"

	"github.com/fakhrulfaiz/agent-memory/internal/bench"
)

func TestBenchmarkSuitePasses100Percent(t *testing.T) {
	rep, err := bench.Run(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("bench.Run: %v", err)
	}
	if rep.Passed != rep.Total || rep.RecallAt5 < 1.0 || rep.Abstention < 1.0 {
		t.Fatalf("expected 100%% benchmark pass, got passed=%d/%d recall@5=%.2f mrr=%.2f abstention=%.2f cases=%+v",
			rep.Passed, rep.Total, rep.RecallAt5, rep.MRR, rep.Abstention, rep.Cases)
	}
}

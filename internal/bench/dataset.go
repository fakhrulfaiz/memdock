package bench

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/embedder"
	"github.com/fakhrulfaiz/memdock/internal/retrieval"
	"github.com/fakhrulfaiz/memdock/internal/store/sqlite"
	"github.com/fakhrulfaiz/memdock/internal/vector"
	"github.com/fakhrulfaiz/memdock/internal/vector/embedded"
)

// Options configures optional Tier-1 (Embedder) and Reranker evaluation during benchmarks.
type Options struct {
	Embedder embedder.Embedder
	Reranker retrieval.Reranker
}

func embedMemories(ctx context.Context, emb embedder.Embedder, vs vector.Store, mems []domain.Memory) error {
	if emb == nil || vs == nil || len(mems) == 0 {
		return nil
	}
	const batchSize = 8
	ensured := false
	for start := 0; start < len(mems); start += batchSize {
		end := start + batchSize
		if end > len(mems) {
			end = len(mems)
		}
		batch := mems[start:end]
		embInfo := emb.Info()
		texts := make([]string, len(batch))
		for i, m := range batch {
			txt := m.Content
			if len(txt) > 1500 {
				txt = txt[:1500]
			}
			texts[i] = embedder.FormatDocumentFor(embInfo, txt)
		}
		vecs, err := emb.Embed(ctx, texts)
		if err != nil {
			return fmt.Errorf("embed bench batch %d..%d: %w", start, end, err)
		}
		if !ensured && len(vecs) > 0 {
			info := emb.Info()
			if info.Dim == 0 {
				info.Dim = len(vecs[0])
			}
			if err := vs.EnsureModel(ctx, info); err != nil {
				return err
			}
			ensured = true
		}
		for i, m := range batch {
			if i >= len(vecs) {
				break
			}
			if err := vs.Upsert(ctx, m.ID, vecs[i], vector.Metadata{Scope: m.Scope}); err != nil {
				return err
			}
		}
	}
	return nil
}

// RunDataset auto-detects and evaluates a JSON benchmark file at Tier 0.
func RunDataset(ctx context.Context, tempDir, datasetPath string, maxCases int) (Report, error) {
	return RunDatasetWithOptions(ctx, tempDir, datasetPath, maxCases, Options{})
}

// RunDatasetWithOptions auto-detects and evaluates a JSON benchmark file (Tier 0, Tier 1 with Embedder, or +Reranker):
//   - Native memdock JSON: {"memories":[...], "cases":[...]}
//   - LoCoMo JSON (locomo10.json): [{"conversation": {...}, "qa": [...]}]
//   - LongMemEval JSON (longmemeval_*.json): [{"question_id":..., "haystack_sessions":..., "question":..., "answer":...}]
func RunDatasetWithOptions(ctx context.Context, tempDir, datasetPath string, maxCases int, opts Options) (Report, error) {
	raw, err := os.ReadFile(datasetPath)
	if err != nil {
		return Report{}, fmt.Errorf("read dataset %s: %w", datasetPath, err)
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return Report{}, fmt.Errorf("dataset %s is empty", datasetPath)
	}

	if strings.HasPrefix(trimmed, "{") {
		return runNativeDataset(ctx, tempDir, raw, maxCases, opts)
	}
	if !strings.HasPrefix(trimmed, "[") {
		return Report{}, fmt.Errorf("unsupported dataset JSON root in %s", datasetPath)
	}

	// Peek first array element to distinguish LoCoMo vs LongMemEval.
	var peek []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &peek); err != nil {
		return Report{}, fmt.Errorf("parse dataset array: %w", err)
	}
	if len(peek) == 0 {
		return Report{}, fmt.Errorf("dataset array is empty")
	}
	if _, ok := peek[0]["haystack_sessions"]; ok {
		return runLongMemEval(ctx, tempDir, raw, maxCases, opts)
	}
	if _, ok := peek[0]["conversation"]; ok {
		return runLoCoMo(ctx, tempDir, raw, maxCases, opts)
	}
	return Report{}, fmt.Errorf("unrecognized JSON array dataset format (expected LoCoMo 'conversation' or LongMemEval 'haystack_sessions')")
}

type nativeDataset struct {
	Memories []struct {
		Namespace string `json:"namespace"`
		Content   string `json:"content"`
		Type      string `json:"type"`
	} `json:"memories"`
	Cases []struct {
		Category   string `json:"category"`
		Namespace  string `json:"namespace"`
		Query      string `json:"query"`
		WantSubstr string `json:"want_substr"`
	} `json:"cases"`
}

func setupBenchEngine(db *sqlite.DB, opts Options) (*retrieval.Engine, vector.Store, error) {
	eng := retrieval.NewEngine(db)
	var vs vector.Store
	if opts.Embedder != nil {
		var err error
		vs, err = embedded.New(db.SQL())
		if err != nil {
			return nil, nil, err
		}
		eng = eng.WithVector(opts.Embedder, vs)
	}
	if opts.Reranker != nil {
		eng = eng.WithReranker(opts.Reranker)
	}
	return eng, vs, nil
}

func runNativeDataset(ctx context.Context, tempDir string, raw []byte, maxCases int, opts Options) (Report, error) {
	var ds nativeDataset
	if err := json.Unmarshal(raw, &ds); err != nil {
		return Report{}, fmt.Errorf("parse native dataset: %w", err)
	}
	db, err := sqlite.Open(filepath.Join(tempDir, "native.db"))
	if err != nil {
		return Report{}, err
	}
	defer db.Close()
	eng, vs, err := setupBenchEngine(db, opts)
	if err != nil {
		return Report{}, err
	}

	var added []domain.Memory
	for _, m := range ds.Memories {
		mem, dedup, err := db.AddMemory(ctx, domain.Memory{
			Scope:   domain.Scope{Namespace: m.Namespace},
			Type:    domain.MemoryType(m.Type),
			Content: m.Content,
		}, "")
		if err != nil {
			return Report{}, err
		}
		if !dedup {
			added = append(added, mem)
		}
	}
	if err := embedMemories(ctx, opts.Embedder, vs, added); err != nil {
		return Report{}, err
	}

	acc := newAccumulator("native")
	for i, tc := range ds.Cases {
		if maxCases > 0 && i >= maxCases {
			break
		}
		start := time.Now()
		res, err := eng.Recall(ctx, domain.RecallQuery{
			Query: tc.Query,
			Scope: domain.Scope{Namespace: tc.Namespace},
			Limit: 5,
		})
		if err != nil {
			return Report{}, err
		}
		acc.record(tc.Category, tc.Query, time.Since(start), res, tc.WantSubstr, nil)
	}
	return acc.finish(), nil
}

type locomoTurn struct {
	Speaker string `json:"speaker"`
	DiaID   string `json:"dia_id"`
	Text    string `json:"text"`
}

type locomoQA struct {
	Question string   `json:"question"`
	Answer   any      `json:"answer"` // string or number in locomo10.json
	Evidence []string `json:"evidence"`
	Category any      `json:"category"` // int or string; 5 = adversarial/abstention
}

type locomoSample struct {
	SampleID     string                     `json:"sample_id"`
	Conversation map[string]json.RawMessage `json:"conversation"`
	QA           []locomoQA                 `json:"qa"`
}

func runLoCoMo(ctx context.Context, tempDir string, raw []byte, maxCases int, opts Options) (Report, error) {
	var samples []locomoSample
	if err := json.Unmarshal(raw, &samples); err != nil {
		return Report{}, fmt.Errorf("parse LoCoMo dataset: %w", err)
	}
	db, err := sqlite.Open(filepath.Join(tempDir, "locomo.db"))
	if err != nil {
		return Report{}, err
	}
	defer db.Close()
	eng, vs, err := setupBenchEngine(db, opts)
	if err != nil {
		return Report{}, err
	}

	acc := newAccumulator("locomo")
	count := 0
	for sIdx, sample := range samples {
		ns := fmt.Sprintf("locomo_%d", sIdx)
		scope := domain.Scope{Namespace: ns}

		var sampleMems []domain.Memory
		// Ingest every session_<N> array in the conversation map.
		for key, val := range sample.Conversation {
			if !strings.HasPrefix(key, "session_") || strings.HasSuffix(key, "_date_time") {
				continue
			}
			var turns []locomoTurn
			if err := json.Unmarshal(val, &turns); err != nil {
				continue
			}
			for _, turn := range turns {
				txt := strings.TrimSpace(turn.Text)
				if txt == "" {
					continue
				}
				content := txt
				if turn.Speaker != "" {
					content = turn.Speaker + ": " + txt
				}
				mem, dedup, err := db.AddMemory(ctx, domain.Memory{
					Scope:      scope,
					Type:       domain.MemoryEpisodic,
					Content:    content,
					SourceType: "locomo",
					SourceRef:  turn.DiaID,
				}, "")
				if err == nil && !dedup {
					sampleMems = append(sampleMems, mem)
				}
			}
		}
		if err := embedMemories(ctx, opts.Embedder, vs, sampleMems); err != nil {
			return Report{}, err
		}

		for _, qa := range sample.QA {
			if maxCases > 0 && count >= maxCases {
				return acc.finish(), nil
			}
			count++
			cat := fmt.Sprintf("cat_%v", qa.Category)
			wantAns := strings.TrimSpace(fmt.Sprintf("%v", qa.Answer))
			if qa.Answer == nil || cat == "cat_5" {
				wantAns = "" // LoCoMo category 5 = adversarial abstention
			}
			evSet := make(map[string]struct{}, len(qa.Evidence))
			for _, ev := range qa.Evidence {
				for _, part := range strings.FieldsFunc(ev, func(r rune) bool { return r == ';' || r == ',' }) {
					if id := strings.TrimSpace(part); id != "" {
						evSet[id] = struct{}{}
					}
				}
			}

			start := time.Now()
			res, err := eng.Recall(ctx, domain.RecallQuery{Query: qa.Question, Scope: scope, Limit: 5})
			if err != nil {
				return Report{}, err
			}
			acc.record(cat, qa.Question, time.Since(start), res, wantAns, evSet)
		}
	}
	return acc.finish(), nil
}

type longMemEvalItem struct {
	QuestionID        string `json:"question_id"`
	QuestionType      string `json:"question_type"`
	Question          string `json:"question"`
	Answer            any    `json:"answer"`
	AnswerSessionIDs  []any  `json:"answer_session_ids"`
	HaystackSessionID []any  `json:"haystack_session_ids"`
	HaystackSessions  [][]struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"haystack_sessions"`
}

func runLongMemEval(ctx context.Context, tempDir string, raw []byte, maxCases int, opts Options) (Report, error) {
	var items []longMemEvalItem
	if err := json.Unmarshal(raw, &items); err != nil {
		return Report{}, fmt.Errorf("parse LongMemEval dataset: %w", err)
	}
	db, err := sqlite.Open(filepath.Join(tempDir, "longmemeval.db"))
	if err != nil {
		return Report{}, err
	}
	defer db.Close()
	eng, vs, err := setupBenchEngine(db, opts)
	if err != nil {
		return Report{}, err
	}

	acc := newAccumulator("longmemeval")
	for i, item := range items {
		if maxCases > 0 && i >= maxCases {
			break
		}
		ns := fmt.Sprintf("lme_%d", i)
		scope := domain.Scope{Namespace: ns}

		var itemMems []domain.Memory
		for sIdx, sess := range item.HaystackSessions {
			sessID := strconv.Itoa(sIdx)
			if sIdx < len(item.HaystackSessionID) {
				sessID = fmt.Sprintf("%v", item.HaystackSessionID[sIdx])
			}
			for _, msg := range sess {
				txt := strings.TrimSpace(msg.Content)
				if txt == "" {
					continue
				}
				mem, dedup, err := db.AddMemory(ctx, domain.Memory{
					Scope:      scope,
					Type:       domain.MemoryEpisodic,
					Content:    txt,
					SourceType: "longmemeval",
					SourceRef:  sessID,
				}, "")
				if err == nil && !dedup {
					itemMems = append(itemMems, mem)
				}
			}
		}
		if err := embedMemories(ctx, opts.Embedder, vs, itemMems); err != nil {
			return Report{}, err
		}

		isAbstention := strings.HasSuffix(item.QuestionID, "_abs")
		wantAns := ""
		if !isAbstention && item.Answer != nil {
			wantAns = strings.TrimSpace(fmt.Sprintf("%v", item.Answer))
		}
		ansSess := make(map[string]struct{}, len(item.AnswerSessionIDs))
		for _, id := range item.AnswerSessionIDs {
			ansSess[fmt.Sprintf("%v", id)] = struct{}{}
		}

		start := time.Now()
		res, err := eng.Recall(ctx, domain.RecallQuery{Query: item.Question, Scope: scope, Limit: 5})
		if err != nil {
			return Report{}, err
		}
		cat := item.QuestionType
		if cat == "" {
			cat = "longmemeval"
		}
		acc.record(cat, item.Question, time.Since(start), res, wantAns, ansSess)
	}
	return acc.finish(), nil
}

type accumulator struct {
	rep          Report
	latencies    []time.Duration
	recallCases  int
	recallAt1    int
	recallHits   int
	mrrSum       float64
	abstainCases int
	abstainHits  int
}

func newAccumulator(format string) *accumulator {
	return &accumulator{rep: Report{Format: format}}
}

func (a *accumulator) record(cat, query string, dur time.Duration, res []domain.RecallResult, wantSubstr string, wantRefs map[string]struct{}) {
	a.latencies = append(a.latencies, dur)
	cr := CaseResult{Category: cat, Query: query, Latency: dur}

	if wantSubstr == "" && len(wantRefs) == 0 {
		a.abstainCases++
		cr.Passed = len(res) == 0
		if cr.Passed {
			a.abstainHits++
		}
	} else {
		a.recallCases++
		wantLow := strings.ToLower(wantSubstr)
		for i, r := range res {
			matchedRef := false
			if len(wantRefs) > 0 && r.Memory.SourceRef != "" {
				_, matchedRef = wantRefs[r.Memory.SourceRef]
			}
			matchedText := wantLow != "" && strings.Contains(strings.ToLower(r.Memory.Content), wantLow)
			if matchedRef || matchedText {
				cr.Rank = i + 1
				break
			}
		}
		cr.Passed = cr.Rank > 0 && cr.Rank <= 5
		if cr.Passed {
			a.recallHits++
			if cr.Rank == 1 {
				a.recallAt1++
			}
			a.mrrSum += 1.0 / float64(cr.Rank)
		}
	}
	a.rep.Total++
	if cr.Passed {
		a.rep.Passed++
	}
	a.rep.Cases = append(a.rep.Cases, cr)
}

func (a *accumulator) finish() Report {
	if a.recallCases > 0 {
		a.rep.RecallAt1 = float64(a.recallAt1) / float64(a.recallCases)
		a.rep.RecallAt5 = float64(a.recallHits) / float64(a.recallCases)
		a.rep.MRR = a.mrrSum / float64(a.recallCases)
	}
	if a.abstainCases > 0 {
		a.rep.Abstention = float64(a.abstainHits) / float64(a.abstainCases)
	}
	sort.Slice(a.latencies, func(i, j int) bool { return a.latencies[i] < a.latencies[j] })
	if len(a.latencies) > 0 {
		a.rep.P50Latency = a.latencies[len(a.latencies)/2]
		p95Idx := int(float64(len(a.latencies))*0.95+0.9999) - 1
		if p95Idx < 0 {
			p95Idx = 0
		}
		if p95Idx >= len(a.latencies) {
			p95Idx = len(a.latencies) - 1
		}
		a.rep.P95Latency = a.latencies[p95Idx]
	}
	return a.rep
}

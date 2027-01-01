package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/fakhrulfaiz/memdock/internal/bench"
)

const maxBenchUploadBytes = 32 << 20 // 32 MiB for LoCoMo / LongMemEval JSON datasets

func (s *server) handleRunBench(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DatasetJSON string `json:"dataset_json"`
		Max         int    `json:"max"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBenchUploadBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	dir, err := os.MkdirTemp("", "memdock-ui-bench-*")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer os.RemoveAll(dir)

	var rep bench.Report
	if strings.TrimSpace(req.DatasetJSON) != "" {
		dsPath := filepath.Join(dir, "dataset.json")
		if err := os.WriteFile(dsPath, []byte(req.DatasetJSON), 0o600); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		rep, err = bench.RunDataset(r.Context(), dir, dsPath, req.Max)
	} else {
		rep, err = bench.Run(r.Context(), dir)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

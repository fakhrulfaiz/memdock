package sqlite_test

import (
	"context"
	"testing"
	"time"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
)

func TestBiTemporalAsOfQueries(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	alice, err := db.UpsertEntity(ctx, domain.Entity{Namespace: "default", Name: "Alice", Type: "person"})
	if err != nil {
		t.Fatalf("upsert Alice: %v", err)
	}
	nyc, err := db.UpsertEntity(ctx, domain.Entity{Namespace: "default", Name: "NYC", Type: "concept"})
	if err != nil {
		t.Fatalf("upsert NYC: %v", err)
	}
	austin, err := db.UpsertEntity(ctx, domain.Entity{Namespace: "default", Name: "Austin", Type: "concept"})
	if err != nil {
		t.Fatalf("upsert Austin: %v", err)
	}

	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t1 := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

	eNYC, err := db.AddEdge(ctx, domain.Edge{
		Namespace:      "default",
		SourceEntityID: alice.ID,
		TargetEntityID: nyc.ID,
		Relation:       "lives_in",
		ValidFrom:      t0,
	})
	if err != nil {
		t.Fatalf("add NYC edge: %v", err)
	}
	if err := db.ExpireEdge(ctx, eNYC.ID, t2); err != nil {
		t.Fatalf("expire NYC edge: %v", err)
	}
	_, err = db.AddEdge(ctx, domain.Edge{
		Namespace:      "default",
		SourceEntityID: alice.ID,
		TargetEntityID: austin.ID,
		Relation:       "lives_in",
		ValidFrom:      t2,
	})
	if err != nil {
		t.Fatalf("add Austin edge: %v", err)
	}

	// As of T1 (before move): only NYC is valid.
	_, edgesT1, err := db.QueryGraph(ctx, "default", &t1)
	if err != nil || len(edgesT1) != 1 || edgesT1[0].TargetEntityID != nyc.ID {
		t.Fatalf("as_of T1: expected NYC only, got %+v err=%v", edgesT1, err)
	}

	// As of T2 (exact boundary [valid_from, valid_to)): NYC is gone, Austin is valid.
	_, edgesT2, err := db.QueryGraph(ctx, "default", &t2)
	if err != nil || len(edgesT2) != 1 || edgesT2[0].TargetEntityID != austin.ID {
		t.Fatalf("as_of T2: expected Austin only, got %+v err=%v", edgesT2, err)
	}

	// Current view (nil as_of): Austin only.
	_, edgesNow, err := db.QueryGraph(ctx, "default", nil)
	if err != nil || len(edgesNow) != 1 || edgesNow[0].TargetEntityID != austin.ID {
		t.Fatalf("current: expected Austin only, got %+v err=%v", edgesNow, err)
	}

	// Same-second fractional vs whole-second boundary (regression test for RFC3339Nano '.' < 'Z' bug).
	tWhole := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	tFrac := time.Date(2026, 7, 1, 0, 0, 0, 500_000_000, time.UTC)
	_, err = db.AddEdge(ctx, domain.Edge{
		Namespace:      "default",
		SourceEntityID: alice.ID,
		TargetEntityID: nyc.ID,
		Relation:       "visited",
		ValidFrom:      tFrac,
	})
	if err != nil {
		t.Fatalf("add fractional edge: %v", err)
	}
	_, edgesAtWhole, err := db.QueryGraph(ctx, "default", &tWhole)
	if err != nil {
		t.Fatalf("query at whole second: %v", err)
	}
	for _, ed := range edgesAtWhole {
		if ed.Relation == "visited" {
			t.Fatalf("edge starting at +0.5s must NOT be visible at +0.0s")
		}
	}
}

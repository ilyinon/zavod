package store

import (
	"context"
	"errors"
	"testing"

	"reviewloop/internal/contract"
)

func TestAtomicClaim(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	claim := Claim{Source: "jira", Issue: "42", Queued: 1, Daily: 2}
	create := func() error {
		_, err := db.CreateWithClaim(ctx, contract.Run{ID: contract.ID(), Status: "queued"}, contract.ID(), "test", nil, &claim)
		return err
	}
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- create() }()
	}
	a, b := <-results, <-results
	if a == nil {
		a, b = b, a
	}
	if !errors.Is(a, ErrClaimed) || b != nil {
		t.Fatal(a, b)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	q, err := db.Queue(ctx)
	if err != nil || len(q) != 1 || !q[0].Run.Scheduled {
		t.Fatal(q, err)
	}
	if !errors.Is(create(), ErrClaimed) {
		t.Fatal("duplicate after restart")
	}
	claim.Issue = "other"
	if !errors.Is(create(), ErrCapacity) {
		t.Fatal("capacity")
	}
	claim.Issue = "42"
	claim.Generation = 1
	if !errors.Is(create(), ErrClaimed) {
		t.Fatal("active generation replaced")
	}
	if err = db.Update(ctx, q[0].Run.ID, func(r *contract.Run) error { r.Status = "cancelled"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err = create(); err != nil {
		t.Fatal(err)
	}
	claim.Queued = 4
	claim.Issue = "next"
	if !errors.Is(create(), ErrCapacity) {
		t.Fatal("daily capacity")
	}
}

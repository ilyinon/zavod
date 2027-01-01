package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"reviewloop/internal/contract"
)

func BenchmarkAuditSnapshot(b *testing.B) {
	for _, name := range []string{"Snapshot", "Queue"} {
		b.Run(name, func(b *testing.B) {
			for _, n := range []int{10, 100, 1000} {
				b.Run(fmt.Sprint(n), func(b *testing.B) {
					s, err := Open(b.TempDir())
					if err != nil {
						b.Fatal(err)
					}
					defer s.Close()
					tx, err := s.DB.Begin()
					if err != nil {
						b.Fatal(err)
					}
					defer tx.Rollback()
					for i := 0; i < n; i++ {
						r := contract.Run{ID: contract.ID(), Status: "delivered", Task: strings.Repeat("x", 1024), Plan: strings.Repeat("x", 4096), CandidateSHA: strings.Repeat("a", 40), Phase: "verify_delivery"}
						data, err := json.Marshal(r)
						if err != nil {
							b.Fatal(err)
						}
						if _, err = tx.Exec("INSERT INTO runs(id,data) VALUES(?,?)", r.ID, data); err != nil {
							b.Fatal(err)
						}
					}
					if err = tx.Commit(); err != nil {
						b.Fatal(err)
					}
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						if name == "Queue" {
							items, err := s.Queue(context.Background())
							if err != nil || len(items) != 0 {
								b.Fatalf("idle queue: %d items, %v", len(items), err)
							}
							continue
						}
						snp, err := s.Snapshot(context.Background())
						if err != nil {
							b.Fatal(err)
						}
						if len(snp.Runs) != n {
							b.Fatalf("got %d runs, want %d", len(snp.Runs), n)
						}
					}
				})
			}
		})
	}
}

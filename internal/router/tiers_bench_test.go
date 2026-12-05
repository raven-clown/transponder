package router_test

import (
	"testing"

	"github.com/raven-clown/transponder/internal/provider/echo"
	"github.com/raven-clown/transponder/internal/router"
)

// BenchmarkPlanTiers plans a pool of three targets in one tier and a fallback in a second,
// with calls running on the pool, so every plan sorts the tier. It is in a file of its own
// because tiers are newer than the tag router_bench_test.go also runs on.
func BenchmarkPlanTiers(b *testing.B) {
	gpus := []router.Target{
		{Provider: echo.New("gpu1"), Type: "openai", Tier: 1, Weight: 2},
		{Provider: echo.New("gpu2"), Type: "openai", Tier: 1},
		{Provider: echo.New("gpu3"), Type: "openai", Tier: 1},
		{Provider: echo.New("cloud"), Type: "openai", Model: "gpt-5-mini", Tier: 2},
	}
	r := router.New([]router.Route{{Match: "qwen3-32b", Targets: gpus}})
	p, err := r.Plan("qwen3-32b")
	if err != nil {
		b.Fatal(err)
	}
	for i, t := range p.Targets[:3] {
		for range i + 1 {
			defer r.Begin(t)()
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := r.Plan("qwen3-32b"); err != nil {
			b.Fatal(err)
		}
	}
}

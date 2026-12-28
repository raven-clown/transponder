package router

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/provider/echo"
)

func TestResolve(t *testing.T) {
	a, b := echo.New("a"), echo.New("b")
	r := New([]Route{
		{Match: "fast", Targets: []Target{{Provider: a, Type: "echo", Model: "small"}}},
		{Match: "gpt-*", Targets: []Target{{Provider: b, Type: "openai"}, {Provider: a, Type: "echo"}}},
		{Match: "gpt-4o", Targets: []Target{{Provider: a, Type: "echo"}}},
	})
	tests := []struct {
		model    string
		route    string
		provider string
		typ      string
		upstream string
	}{
		{"fast", "fast", "a", "echo", "small"},
		{"gpt-5", "gpt-*", "b", "openai", "gpt-5"},
		{"gpt-4o", "gpt-*", "b", "openai", "gpt-4o"},
	}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			got, err := r.Resolve(tt.model)
			if err != nil {
				t.Fatal(err)
			}
			if got.Route != tt.route || got.Provider.Name() != tt.provider || got.Type != tt.typ || got.Model != tt.upstream {
				t.Fatalf("Resolve(%q) = %+v", tt.model, got)
			}
		})
	}
	if _, err := r.Resolve("claude-x"); !errors.Is(err, ErrNoRoute) {
		t.Fatalf("Resolve(claude-x) err = %v", err)
	}
}

func TestGlobMatchesSlashes(t *testing.T) {
	e := echo.New("a")
	r := New([]Route{
		{Match: "hf.co/*", Targets: []Target{{Provider: e, Type: "echo", Model: "hf"}}},
		{Match: "gpt-?", Targets: []Target{{Provider: e, Type: "echo", Model: "one"}}},
		{Match: "*", Targets: []Target{{Provider: e, Type: "echo"}}},
	})
	for model, want := range map[string]string{
		"hf.co/user/repo":                  "hf",
		"gpt-5":                            "one",
		"meta-llama/Llama-3.1-8B-Instruct": "meta-llama/Llama-3.1-8B-Instruct",
		"gpt-5.1":                          "gpt-5.1",
		"a.b+c(d)":                         "a.b+c(d)",
	} {
		got, err := r.Resolve(model)
		if err != nil || got.Model != want {
			t.Errorf("Resolve(%q) = %+v, %v; want model %q", model, got, err, want)
		}
	}
}

func TestBadGlobNeverMatches(t *testing.T) {
	r := New([]Route{{Match: "a[", Targets: []Target{{Provider: echo.New("a"), Type: "echo"}}}})
	if _, err := r.Resolve("ab"); !errors.Is(err, ErrNoRoute) {
		t.Fatalf("err = %v", err)
	}
}

func TestModels(t *testing.T) {
	e := echo.New("a")
	r := New([]Route{
		{Match: "fast", Targets: []Target{{Provider: e, Model: "gpt-4o-mini"}}},
		{Match: "gpt-*", Targets: []Target{{Provider: e}, {Provider: e, Model: "llama3.2"}}},
		{Match: "embed", Targets: []Target{{Provider: e}}},
		{Match: "fast", Targets: []Target{{Provider: e, Model: "gpt-4o-mini"}}},
		{Match: "q?", Targets: []Target{{Provider: e}}},
	})
	got := r.Models()
	want := []string{"embed", "fast"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Models() = %v, want %v", got, want)
	}
	if got := New([]Route{{Match: "*", Targets: []Target{{Provider: e}}}}).Models(); len(got) != 0 {
		t.Fatalf("catch-all lists %v", got)
	}
}

func planNames(p Plan) string {
	var out []string
	for _, t := range p.Targets {
		out = append(out, t.Provider.Name()+"/"+t.Model)
	}
	return strings.Join(out, " ")
}

func TestPlan(t *testing.T) {
	a, b, c := echo.New("a"), echo.New("b"), echo.New("c")
	r := New([]Route{{Match: "claude-*", Targets: []Target{
		{Provider: a, Type: "anthropic"},
		{Provider: b, Type: "openai", Model: "gpt-5", Free: true},
		{Provider: c, Type: "ollama", Model: "qwen3:8b"},
	}}})
	p, err := r.Plan("claude-x")
	if err != nil {
		t.Fatal(err)
	}
	if p.Route != "claude-*" || planNames(p) != "a/claude-x b/gpt-5 c/qwen3:8b" || !p.Targets[1].Free || p.Targets[1].Type != "openai" || p.Targets[2].Route != "claude-*" {
		t.Fatalf("plan %+v", p)
	}
	if _, err := r.Plan("other"); !errors.Is(err, ErrNoRoute) {
		t.Fatalf("err = %v", err)
	}
	first, _ := r.Resolve("claude-x")
	if first.Provider.Name() != "a" {
		t.Fatalf("Resolve = %+v", first)
	}
}

func TestPlanCarriesAttemptTimeout(t *testing.T) {
	r := New([]Route{{Match: "*", Targets: []Target{
		{Provider: echo.New("local"), AttemptTimeout: 3 * time.Minute},
		{Provider: echo.New("cloud")},
	}}})
	p, err := r.Plan("m")
	if err != nil {
		t.Fatal(err)
	}
	if p.Targets[0].AttemptTimeout != 3*time.Minute || p.Targets[1].AttemptTimeout != 0 {
		t.Fatalf("attempt timeouts %s and %s", p.Targets[0].AttemptTimeout, p.Targets[1].AttemptTimeout)
	}
}

// TestSetCooldownWhileServing changes the cooldown while calls plan and report, which the race
// detector checks now that the settings are read without a lock.
func TestSetCooldownWhileServing(t *testing.T) {
	r := New([]Route{{Match: "*", Targets: []Target{{Provider: echo.New("a")}, {Provider: echo.New("b")}}}})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 200 {
				p, err := r.Plan("m")
				if err != nil {
					t.Error(err)
					return
				}
				r.Report(p.Targets[0], false)
			}
		})
	}
	wg.Go(func() {
		for i := range 200 {
			r.SetCooldown(1+i%3, time.Duration(i)*time.Millisecond, time.Now)
		}
	})
	wg.Wait()
	if p, err := r.Plan("m"); err != nil || len(p.Targets) != 2 {
		t.Fatalf("plan %+v, %v", p, err)
	}
}

func TestCooldown(t *testing.T) {
	a, b := echo.New("a"), echo.New("b")
	now := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	r := New([]Route{{Match: "*", Targets: []Target{{Provider: a}, {Provider: b}}}})
	r.SetCooldown(3, 30*time.Second, func() time.Time { return now })
	plan := func() Plan { p, _ := r.Plan("m"); return p }
	primary := plan().Targets[0]

	r.Report(primary, false)
	r.Report(primary, false)
	if planNames(plan()) != "a/m b/m" {
		t.Fatalf("cooled after two failures: %s", planNames(plan()))
	}
	r.Report(primary, true)
	r.Report(primary, false)
	r.Report(primary, false)
	if planNames(plan()) != "a/m b/m" {
		t.Fatalf("a success did not clear the count: %s", planNames(plan()))
	}
	r.Report(primary, false)
	if planNames(plan()) != "b/m a/m" {
		t.Fatalf("not cooled after three failures in a row: %s", planNames(plan()))
	}
	now = now.Add(31 * time.Second)
	if planNames(plan()) != "a/m b/m" {
		t.Fatalf("still cooled after the cooldown: %s", planNames(plan()))
	}
	r.Report(primary, false)
	if planNames(plan()) != "b/m a/m" {
		t.Fatalf("one more failure after the cooldown did not trip it again: %s", planNames(plan()))
	}
	r.Report(primary, true)
	if planNames(plan()) != "a/m b/m" {
		t.Fatalf("a success did not end the cooldown: %s", planNames(plan()))
	}
	other, _ := New([]Route{{Match: "*", Targets: []Target{{Provider: a, Model: "x"}}}}).Plan("m")
	r.Report(other.Targets[0], false)
}

// Cooldowns is what /admin/v1/status shows: the targets still cooling, as a copy the caller
// may keep.
func TestCooldowns(t *testing.T) {
	a, b := echo.New("a"), echo.New("b")
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	r := New([]Route{
		{Match: "fast", Targets: []Target{{Provider: a}}},
		{Match: "gpt-*", Targets: []Target{{Provider: b}}},
	})
	r.SetCooldown(2, 30*time.Second, func() time.Time { return now })

	if got := r.Cooldowns(); len(got) != 0 {
		t.Fatalf("cooldowns before any failure = %+v", got)
	}

	fast, err := r.Resolve("fast")
	if err != nil {
		t.Fatal(err)
	}
	r.Report(fast, false)
	if got := r.Cooldowns(); len(got) != 0 {
		t.Fatalf("reported after one failure, before the target cools: %+v", got)
	}
	r.Report(fast, false)

	gpt, err := r.Resolve("gpt-5")
	if err != nil {
		t.Fatal(err)
	}
	if gpt.Provider.Name() != "b" {
		t.Fatalf("gpt-5 goes to %q, want b", gpt.Provider.Name())
	}
	r.Report(gpt, false)
	r.Report(gpt, false)

	want := []Cooldown{
		{Route: "fast", Provider: "a", Model: "fast", Failures: 2, Until: now.Add(30 * time.Second)},
		{Route: "gpt-*", Provider: "b", Model: "gpt-5", Failures: 2, Until: now.Add(30 * time.Second)},
	}
	got := r.Cooldowns()
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("cooldowns = %+v, want %+v", got, want)
	}

	// The list is a copy: changing it does not change the router.
	got[0].Failures = 99
	if again := r.Cooldowns(); again[0].Failures != 2 {
		t.Fatalf("cooldowns share the router's record: %+v", again)
	}

	now = now.Add(31 * time.Second)
	if got := r.Cooldowns(); len(got) != 0 {
		t.Fatalf("cooldowns after the cooldown ended = %+v", got)
	}

	// A failure after the cooldown ends trips it again on the count kept since the last
	// success, and the other target's ended entry stays out.
	r.Report(fast, false)
	if got := r.Cooldowns(); len(got) != 1 || got[0].Provider != "a" || got[0].Failures != 3 {
		t.Fatalf("cooldowns after cooling again = %+v", got)
	}
	r.Report(fast, true)
	if got := r.Cooldowns(); len(got) != 0 {
		t.Fatalf("cooldowns after a success = %+v", got)
	}
}

// A cooldown belongs to the provider and model, so one target of two routes is one entry, and
// the route it names is the one whose attempt failed last.
func TestCooldownNamesTheRouteThatFailedLast(t *testing.T) {
	a := echo.New("a")
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	r := New([]Route{
		{Match: "fast", Targets: []Target{{Provider: a, Model: "shared"}}},
		{Match: "slow", Targets: []Target{{Provider: a, Model: "shared"}}},
	})
	r.SetCooldown(1, time.Minute, func() time.Time { return now })

	fast, err := r.Resolve("fast")
	if err != nil {
		t.Fatal(err)
	}
	slow, err := r.Resolve("slow")
	if err != nil {
		t.Fatal(err)
	}
	r.Report(fast, false)
	if got := r.Cooldowns(); len(got) != 1 || got[0].Route != "fast" || got[0].Model != "shared" {
		t.Fatalf("cooldowns after a failure on the fast route = %+v", got)
	}
	r.Report(slow, false)
	if got := r.Cooldowns(); len(got) != 1 || got[0].Route != "slow" || got[0].Failures != 2 {
		t.Fatalf("cooldowns after a failure on the slow route = %+v", got)
	}
}

// A reload builds a new router; it keeps the targets' failures, including ones calls still
// running on the old router report afterwards.
func TestKeepHealth(t *testing.T) {
	a, b := echo.New("a"), echo.New("b")
	now := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	routes := []Route{{Match: "*", Targets: []Target{{Provider: a}, {Provider: b}}}}
	old := New(routes)
	old.SetCooldown(3, 30*time.Second, func() time.Time { return now })
	primary, _ := old.Resolve("m")
	for range 3 {
		old.Report(primary, false)
	}
	next := New(routes)
	next.SetCooldown(3, 30*time.Second, func() time.Time { return now })
	next.KeepHealth(old)
	if p, _ := next.Plan("m"); planNames(p) != "b/m a/m" {
		t.Fatalf("the cooldown was lost on reload: %s", planNames(p))
	}
	if got := next.Cooldowns(); len(got) != 1 || got[0].Provider != "a" || got[0].Model != "m" || got[0].Route != "*" {
		t.Fatalf("cooldowns after a reload = %+v", got)
	}
	old.Report(primary, true)
	if p, _ := next.Plan("m"); planNames(p) != "a/m b/m" {
		t.Fatalf("a success reported on the old router did not reach the new one: %s", planNames(p))
	}
	if got := next.Cooldowns(); len(got) != 0 {
		t.Fatalf("cooldowns after a success on the old router = %+v", got)
	}
	next.KeepHealth(nil)
	if p, _ := next.Plan("m"); planNames(p) != "a/m b/m" {
		t.Fatalf("plan %s", planNames(p))
	}
}

// Calls that wait while the config reloads still count against max_queued afterwards.
func TestQueueCountSurvivesReload(t *testing.T) {
	routes := func(limit int) []Route {
		return []Route{{Match: "other", Targets: []Target{{Provider: echo.New("a")}}},
			{Match: "m", MaxQueued: limit, Targets: []Target{{Provider: echo.New("a")}}}}
	}
	for _, before := range []int{0, 1} {
		t.Run("max_queued "+strconv.Itoa(before)+" before", func(t *testing.T) {
			old := New(routes(before))
			waiting, _ := old.Plan("m")
			if !waiting.TryQueue() {
				t.Fatal("an empty queue refused a call")
			}
			// The route moves to another position, so the count goes by its match.
			next := New(routes(1)[1:])
			next.KeepHealth(old)
			p, _ := next.Plan("m")
			if p.TryQueue() {
				t.Fatal("the call waiting since before the reload was not counted")
			}
			waiting.Unqueue()
			if !p.TryQueue() {
				t.Fatal("the place was not given back on the new router")
			}
		})
	}
	t.Run("route removed and added back", func(t *testing.T) {
		old := New(routes(1))
		waiting, _ := old.Plan("m")
		waiting.TryQueue()
		without := New(routes(1)[:1])
		without.KeepHealth(old)
		back := New(routes(1))
		back.KeepHealth(without)
		if p, _ := back.Plan("m"); p.TryQueue() {
			t.Fatal("the call waiting since before the removal was not counted")
		}
	})
}

// A call planned before a reload queues under the limit in force when it queues.
func TestQueueLimitChangesOnReload(t *testing.T) {
	for _, tt := range []struct {
		before, after int
		want          bool
	}{{0, 1, false}, {1, 0, true}, {1, 5, true}, {5, 1, false}} {
		t.Run(strconv.Itoa(tt.before)+" to "+strconv.Itoa(tt.after), func(t *testing.T) {
			routes := func(limit int) []Route {
				return []Route{{Match: "m", MaxQueued: limit, Targets: []Target{{Provider: echo.New("a")}}}}
			}
			old := New(routes(tt.before))
			waiting, _ := old.Plan("m")
			waiting.TryQueue()
			planned, _ := old.Plan("m")
			New(routes(tt.after)).KeepHealth(old)
			if got := planned.TryQueue(); got != tt.want {
				t.Fatalf("queued = %v, want %v", got, tt.want)
			}
		})
	}
}

// Stored routes can repeat a match. The first one serves, so its limit is the one that counts.
func TestQueueLimitOfFirstRepeatedMatch(t *testing.T) {
	for _, tt := range []struct {
		first, second int
		want          bool
	}{{1, 0, false}, {0, 1, true}} {
		t.Run(strconv.Itoa(tt.first)+" then "+strconv.Itoa(tt.second), func(t *testing.T) {
			targets := []Target{{Provider: echo.New("a")}}
			r := New([]Route{{Match: "m", MaxQueued: tt.first, Targets: targets}, {Match: "m", MaxQueued: tt.second, Targets: targets}})
			p, _ := r.Plan("m")
			p.TryQueue()
			if got := p.TryQueue(); got != tt.want {
				t.Fatalf("second call queued = %v, want %v", got, tt.want)
			}
		})
	}
}

// Only a wildcard route with a target that sets no model sends the caller's own name upstream.
func TestModelFromCaller(t *testing.T) {
	a := echo.New("a")
	r := New([]Route{
		{Match: "fast", Targets: []Target{{Provider: a, Model: "small"}}},
		{Match: "gpt-4o", Targets: []Target{{Provider: a}}},
		{Match: "gpt-?", Targets: []Target{{Provider: a}}},
		{Match: "*", Targets: []Target{{Provider: a, Model: "pinned"}, {Provider: a}}},
	})
	tests := []struct {
		model string
		want  []bool
	}{
		{"fast", []bool{false}},
		{"gpt-4o", []bool{false}},
		{"gpt-5", []bool{true}},
		{"anything", []bool{false, true}},
	}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			p, err := r.Plan(tt.model)
			if err != nil {
				t.Fatal(err)
			}
			got := make([]bool, len(p.Targets))
			for i, target := range p.Targets {
				got[i] = target.ModelFromCaller
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ModelFromCaller = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPlanTiers(t *testing.T) {
	gpu1, gpu2, gpu3, cloud := echo.New("gpu1"), echo.New("gpu2"), echo.New("gpu3"), echo.New("cloud")
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		targets []Target
		// busy is how many attempts are running on each provider before the plan is made.
		busy map[string]int
		// cool lists providers put in cooldown before the plan is made.
		cool []string
		want string
	}{
		{name: "no tiers keeps the listed order",
			targets: []Target{{Provider: cloud}, {Provider: gpu1}, {Provider: gpu2}},
			busy:    map[string]int{"cloud": 5},
			want:    "cloud/m gpu1/m gpu2/m"},
		{name: "the lower tier goes first",
			targets: []Target{{Provider: cloud, Tier: 2}, {Provider: gpu1, Tier: 1}, {Provider: gpu2, Tier: 1}},
			want:    "gpu1/m gpu2/m cloud/m"},
		{name: "a weighted target with more in flight goes after a quiet one",
			targets: []Target{{Provider: gpu1, Tier: 1, Weight: 2}, {Provider: gpu2, Tier: 1, Weight: 1}, {Provider: cloud, Tier: 2}},
			busy:    map[string]int{"gpu1": 2},
			want:    "gpu2/m gpu1/m cloud/m"},
		{name: "weight lowers the score",
			targets: []Target{{Provider: gpu2, Tier: 1, Weight: 1}, {Provider: gpu1, Tier: 1, Weight: 2}, {Provider: cloud, Tier: 2}},
			busy:    map[string]int{"gpu1": 1, "gpu2": 1},
			want:    "gpu1/m gpu2/m cloud/m"},
		{name: "in flight counts only inside a tier",
			targets: []Target{{Provider: gpu1, Tier: 1}, {Provider: gpu2, Tier: 1}, {Provider: cloud, Tier: 2}},
			busy:    map[string]int{"gpu1": 3, "gpu2": 1},
			want:    "gpu2/m gpu1/m cloud/m"},
		{name: "a tier-1 target in cooldown goes after the tier-2 target",
			targets: []Target{{Provider: gpu1, Tier: 1}, {Provider: gpu2, Tier: 1}, {Provider: cloud, Tier: 2}},
			cool:    []string{"gpu1"},
			want:    "gpu2/m cloud/m gpu1/m"},
		{name: "three in a tier",
			targets: []Target{{Provider: gpu1, Tier: 1, Weight: 3}, {Provider: gpu2, Tier: 1}, {Provider: gpu3, Tier: 1, Weight: 2}},
			busy:    map[string]int{"gpu1": 6, "gpu2": 1, "gpu3": 1},
			want:    "gpu3/m gpu2/m gpu1/m"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := New([]Route{{Match: "m", Targets: tt.targets}})
			r.SetRand(func(int) int { return 0 })
			r.SetCooldown(1, time.Minute, func() time.Time { return now })
			for _, target := range tt.targets {
				res := Resolved{Route: "m", Provider: target.Provider, Model: "m"}
				for range tt.busy[target.Provider.Name()] {
					r.Begin(res)
				}
				for _, name := range tt.cool {
					if name == target.Provider.Name() {
						r.Report(res, false)
					}
				}
			}
			p, err := r.Plan("m")
			if err != nil {
				t.Fatal(err)
			}
			if got := planNames(p); got != tt.want {
				t.Fatalf("plan %s, want %s", got, tt.want)
			}
		})
	}
}

// Ties inside a tier are broken at random, so a pool of equal targets shares the calls.
func TestPlanTiesAreRandom(t *testing.T) {
	gpu1, gpu2 := echo.New("gpu1"), echo.New("gpu2")
	r := New([]Route{{Match: "m", Targets: []Target{{Provider: gpu1, Tier: 1}, {Provider: gpu2, Tier: 1}}}})
	draws := []int{0, 1, 1, 0}
	r.SetRand(func(n int) int {
		v := draws[0] % n
		draws = append(draws[1:], draws[0])
		return v
	})
	first := map[string]int{}
	for range 4 {
		p, err := r.Plan("m")
		if err != nil {
			t.Fatal(err)
		}
		first[p.Targets[0].Provider.Name()]++
	}
	if first["gpu1"] == 0 || first["gpu2"] == 0 {
		t.Fatalf("first choices %v, want both", first)
	}
}

// Weight shares out the calls running at once, not calls over time: calls that never overlap
// all go to the heavier target, and calls that overlap split two to one.
func TestPlanWeightSharesConcurrentCalls(t *testing.T) {
	gpu1, gpu2 := echo.New("gpu1"), echo.New("gpu2")
	r := New([]Route{{Match: "m", Targets: []Target{{Provider: gpu1, Tier: 1, Weight: 2}, {Provider: gpu2, Tier: 1}}}})
	pick := func() Resolved {
		p, err := r.Plan("m")
		if err != nil {
			t.Fatal(err)
		}
		return p.Targets[0]
	}
	sequential := map[string]int{}
	for range 10 {
		target := pick()
		sequential[target.Provider.Name()]++
		r.Begin(target)()
	}
	if sequential["gpu1"] != 10 {
		t.Fatalf("calls one at a time went %v, want all on gpu1", sequential)
	}
	overlapping := map[string]int{}
	for range 6 {
		target := pick()
		overlapping[target.Provider.Name()]++
		defer r.Begin(target)()
	}
	if overlapping["gpu1"] != 4 || overlapping["gpu2"] != 2 {
		t.Fatalf("six calls running at once went %v, want 4 and 2", overlapping)
	}
}

// Calls planned at the same moment, before any attempt has begun, see each other: Claim counts
// the first target of each plan as running while it orders the next.
func TestClaimSpreadsABurst(t *testing.T) {
	gpu1, gpu2 := echo.New("gpu1"), echo.New("gpu2")
	r := New([]Route{{Match: "m", Targets: []Target{{Provider: gpu1, Tier: 1, Weight: 2}, {Provider: gpu2, Tier: 1}}}})
	const calls = 30
	start := make(chan struct{})
	type claimed struct {
		name string
		end  func()
	}
	got := make(chan claimed, calls)
	for range calls {
		go func() {
			<-start
			p, end, err := r.Claim("m")
			if err != nil {
				t.Error(err)
			}
			got <- claimed{p.Targets[0].Provider.Name(), end}
		}()
	}
	close(start)
	counts := map[string]int{}
	var ends []func()
	for range calls {
		c := <-got
		counts[c.name]++
		ends = append(ends, c.end)
	}
	if counts["gpu1"] != 20 || counts["gpu2"] != 10 {
		t.Fatalf("a burst of %d calls went %v, want 20 and 10", calls, counts)
	}
	for _, end := range ends {
		end()
		end()
	}
	if got := r.Upstreams(); len(got) != 0 {
		t.Fatalf("upstreams after every claim ended: %+v", got)
	}
}

func TestBeginEnd(t *testing.T) {
	a := echo.New("a")
	routes := []Route{{Match: "m", Targets: []Target{{Provider: a}}}}
	r := New(routes)
	target, err := r.Resolve("m")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Upstreams(); len(got) != 0 {
		t.Fatalf("upstreams before any call = %+v", got)
	}
	end := r.Begin(target)
	second := r.Begin(target)
	if got := r.Upstreams(); !reflect.DeepEqual(got, []Upstream{{Provider: "a", Model: "m", InFlight: 2}}) {
		t.Fatalf("upstreams = %+v", got)
	}
	end()
	end()
	if got := r.Upstreams(); !reflect.DeepEqual(got, []Upstream{{Provider: "a", Model: "m", InFlight: 1}}) {
		t.Fatalf("upstreams after end called twice = %+v", got)
	}
	next := New(routes)
	next.KeepHealth(r)
	if got := next.Upstreams(); len(got) != 1 || got[0].InFlight != 1 {
		t.Fatalf("upstreams after a reload = %+v", got)
	}
	second()
	if got := next.Upstreams(); len(got) != 0 {
		t.Fatalf("a call ended on the old router was not counted off the new one: %+v", got)
	}
}

// A success reported while other attempts run on the target keeps their count.
func TestReportKeepsInflight(t *testing.T) {
	a := echo.New("a")
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	r := New([]Route{{Match: "m", Targets: []Target{{Provider: a}}}})
	r.SetCooldown(1, time.Minute, func() time.Time { return now })
	target, _ := r.Resolve("m")
	end := r.Begin(target)
	r.Report(target, false)
	r.Report(target, true)
	if got := r.Upstreams(); len(got) != 1 || got[0].InFlight != 1 {
		t.Fatalf("upstreams = %+v", got)
	}
	end()
	if got := r.Upstreams(); len(got) != 0 {
		t.Fatalf("upstreams after the call = %+v", got)
	}
}

func TestInflightTableBounded(t *testing.T) {
	a := echo.New("a")
	r := New([]Route{{Match: "*", Targets: []Target{{Provider: a}}}})
	for i := range 2000 {
		target, err := r.Resolve("made-up-" + strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		end := r.Begin(target)
		end()
	}
	if n := len(r.health.m); n != 0 {
		t.Fatalf("%d entries left behind", n)
	}
}

// A table full of targets with calls running cannot be swept, so it is not scanned again on
// every new name: each sweep waits for the table to double. Without that, a caller sending
// fresh model names to a wildcard route would scan the whole table under the lock every call.
func TestSweepWithCallsRunning(t *testing.T) {
	r := New([]Route{{Match: "*", Targets: []Target{{Provider: echo.New("a")}}}})
	var ends []func()
	for i := range 3 * maxHealth {
		_, end, err := r.Claim("made-up-" + strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		ends = append(ends, end)
	}
	if r.health.sweeps > 2 {
		t.Fatalf("%d sweeps for %d new names", r.health.sweeps, 3*maxHealth)
	}
	for _, end := range ends {
		end()
	}
	if n := len(r.health.m); n != 0 {
		t.Fatalf("%d entries left once every call ended", n)
	}
	// Once the calls are gone, the table is held to its bound again, not to the size the
	// burst left the next sweep at.
	for i := range 4 * maxHealth {
		r.Report(Resolved{Provider: echo.New("a"), Model: "failed-" + strconv.Itoa(i)}, false)
	}
	if n := len(r.health.m); n > maxHealth+1 {
		t.Fatalf("%d entries kept", n)
	}
}

func TestHealthIsBounded(t *testing.T) {
	a := echo.New("a")
	now := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	r := New([]Route{{Match: "*", Targets: []Target{{Provider: a}}}})
	r.SetCooldown(3, 30*time.Second, func() time.Time { return now })
	cooled := Resolved{Provider: a, Model: "kept"}
	for range 3 {
		r.Report(cooled, false)
	}
	for i := range 5000 {
		r.Report(Resolved{Provider: a, Model: "made-up-" + strconv.Itoa(i)}, false)
	}
	if n := len(r.health.m); n > maxHealth+1 {
		t.Fatalf("%d health entries kept", n)
	}
	if h, ok := r.health.m[healthKey(cooled)]; !ok || !now.Before(h.until) {
		t.Fatal("a target in cooldown was swept")
	}
}

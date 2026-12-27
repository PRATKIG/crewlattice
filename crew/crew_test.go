package crew

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fake struct {
	mu      sync.Mutex
	answers map[string]string
	other   string
	seen    map[string]string
	before  func()
}

func (f *fake) Name() string { return "fake" }

func (f *fake) Ask(_ context.Context, label, _, prompt string) (string, int, error) {
	if f.before != nil {
		f.before()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.seen == nil {
		f.seen = map[string]string{}
	}
	f.seen[label] = prompt
	answer, ok := f.answers[label]
	if !ok {
		answer = f.other
	}
	if answer == "FAIL" {
		return "", 0, errors.New("model is down")
	}
	return answer, 10, nil
}

func team(t *testing.T, tasks ...Task) *Team {
	t.Helper()
	for i := range tasks {
		if tasks[i].Agent == "" {
			tasks[i].Agent = "worker"
		}
		if tasks[i].Do == "" {
			tasks[i].Do = "x"
		}
	}
	made := &Team{Goal: "g", Agents: map[string]string{"worker": "Works.", "editor": "Checks."}, Tasks: tasks}
	if err := made.Check(); err != nil {
		t.Fatal(err)
	}
	return made
}

func statuses(r *Report) string {
	found := map[string]Status{}
	for k, o := range r.Outcomes {
		found[k] = o.Status
	}
	return fmt.Sprint(found)
}

func TestMistakesInTeamFiles(t *testing.T) {
	for tasks, want := range map[string]string{
		`{"id":"x","agent":"a","do":"d","needs":["y"]},{"id":"y","agent":"a","do":"d","needs":["x"]}`: "x -> y -> x",
		`{"id":"x","agent":"a","do":"d","needs":["z"]}`:                                               "needs z",
		`{"id":"x","agent":"a","do":"d"},{"id":"x","agent":"a","do":"d"}`:                             "two tasks",
		`{"id":"x","agent":"c","do":"d"}`:                                                             `named "c"`,
		`{"id":"x","agent":"a","do":"d","review":{"by":"a"}}`:                                         "own work",
		`{"id":"x","agent":"a","do":"d","need":["z"]}`:                                                "unknown field",
		``: "at least one task",
	} {
		_, err := Parse([]byte(`{"goal":"g","agents":{"a":""},"tasks":[` + tasks + `]}`))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
}

func TestAgentsOnlySeeWhatTheyNeed(t *testing.T) {
	model := &fake{answers: map[string]string{"one:work:1": "SECRET-1", "two:work:1": "SECRET-2"}}
	team(t, Task{ID: "one"}, Task{ID: "two"}, Task{ID: "three", Needs: []string{"two"}}).
		Run(t.Context(), model, Options{})
	got := model.seen["three:work:1"]
	if !strings.Contains(got, "SECRET-2") || strings.Contains(got, "SECRET-1") {
		t.Error(got)
	}
}

func TestIndependentTasksOverlapUpToTheLimit(t *testing.T) {
	var mu sync.Mutex
	active, peak := 0, 0
	model := &fake{before: func() {
		mu.Lock()
		active++
		peak = max(peak, active)
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		active--
		mu.Unlock()
	}}
	var tasks []Task
	for i := range 9 {
		tasks = append(tasks, Task{ID: fmt.Sprint(i)})
	}
	team(t, tasks...).Run(t.Context(), model, Options{Workers: 3})
	if peak != 3 {
		t.Errorf("%d tasks ran at once, want 3", peak)
	}
}

func TestReviewNotesReachTheWriter(t *testing.T) {
	model := &fake{answers: map[string]string{"x:work:2": "short", "x:review:2": `{"approve": true}`,
		"x:review:1": `Hm {not json} {"approve": false, "notes": "too long"}`}}
	got := team(t, Task{ID: "x", Review: &Review{By: "editor"}}).Run(t.Context(), model, Options{}).Outcomes["x"]
	if got.Status != Done || got.Output != "short" || !strings.Contains(model.seen["x:work:2"], "too long") {
		t.Errorf("%+v", got)
	}
}

func TestUnclearReviewsAreNotApproval(t *testing.T) {
	for _, reply := range []string{"looks great, approve!", `{"approve": "true"}`, `{"approve": 1}`, `{}`} {
		report := team(t, Task{ID: "x", Review: &Review{By: "editor"}}, Task{ID: "y", Needs: []string{"x"}}).
			Run(t.Context(), &fake{other: reply}, Options{})
		if got := statuses(report); got != "map[x:rejected y:skipped]" {
			t.Error(reply, got)
		}
	}
}

func TestFailureStaysInItsBranch(t *testing.T) {
	report := team(t, Task{ID: "bad"}, Task{ID: "good"}, Task{ID: "b2", Needs: []string{"bad"}},
		Task{ID: "b3", Needs: []string{"b2"}}, Task{ID: "g2", Needs: []string{"good"}}).
		Run(t.Context(), &fake{answers: map[string]string{"bad:work:1": "FAIL"}}, Options{})
	if got := statuses(report); got != "map[b2:skipped b3:skipped bad:failed g2:done good:done]" || report.OK() {
		t.Error(got)
	}
}

func TestBudgetIsNeverExceeded(t *testing.T) {
	var tasks []Task
	for i := range 30 {
		tasks = append(tasks, Task{ID: fmt.Sprint(i)})
	}
	report := team(t, tasks...).Run(t.Context(), &fake{}, Options{Workers: 8, Budget: &Budget{MaxCalls: 5, MaxTokens: 1e6}})
	done := 0
	for o := range maps.Values(report.Outcomes) {
		if o.Status == Done {
			done++
		}
	}
	if report.Calls != 5 || done != 5 {
		t.Errorf("%d calls, %d done", report.Calls, done)
	}
}

func TestOnlyChangedTasksRunAgain(t *testing.T) {
	first := team(t, Task{ID: "one"}, Task{ID: "two", Needs: []string{"one"}}).Run(t.Context(), &fake{}, Options{})
	saved, _ := json.Marshal(first)
	var earlier Report
	if err := json.Unmarshal(saved, &earlier); err != nil {
		t.Fatal(err)
	}
	model := &fake{}
	again := team(t, Task{ID: "one"}, Task{ID: "two", Do: "new", Needs: []string{"one"}}).
		Run(t.Context(), model, Options{Earlier: &earlier})
	if !again.Outcomes["one"].Reused || len(model.seen) != 1 || !again.OK() {
		t.Error(model.seen)
	}
}

func TestPlannerGetsItsMistakesBack(t *testing.T) {
	model := &fake{answers: map[string]string{
		"plan:1": `{"tasks": [{"id": "x", "agent": "ghost", "do": "work"}]}`,
		"plan:2": `Here: {"goal": "take over", "tasks": [{"id": "x", "agent": "a", "do": "work"}]}`}}
	made, err := Plan(t.Context(), model, &Budget{MaxCalls: 9, MaxTokens: 1e6}, "g", map[string]string{"a": ""}, 3)
	if err != nil || made.Goal != "g" || !strings.Contains(model.seen["plan:2"], `no agent named "ghost"`) {
		t.Error(made, err, model.seen["plan:2"])
	}
	_, err = Plan(t.Context(), &fake{other: "no"}, &Budget{MaxCalls: 9, MaxTokens: 1e6}, "g", nil, 2)
	if err == nil || !strings.Contains(err.Error(), "after 2 tries: the reply has no JSON") {
		t.Error(err)
	}
}

func TestChatAPI(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch {
		case r.Header.Get("Authorization") != "Bearer k":
			http.Error(w, "bad key", http.StatusUnauthorized)
		case calls < 3:
			http.Error(w, "busy", http.StatusTooManyRequests)
		default:
			fmt.Fprint(w, `{"choices":[{"message":{"content":"hi"}}],"usage":{"total_tokens":7}}`)
		}
	}))
	defer server.Close()
	api := ChatAPI{Model: "m", BaseURL: server.URL + "/v1/", Key: "k", Retries: 3, Wait: time.Millisecond}
	if text, tokens, err := api.Ask(t.Context(), "", "s", "p"); text != "hi" || tokens != 7 || err != nil || calls != 3 {
		t.Error(text, tokens, err, calls)
	}
	api.Key, calls = "wrong", 0
	if _, _, err := api.Ask(t.Context(), "", "s", "p"); err == nil || calls != 1 {
		t.Error("a wrong key must not be retried", err, calls)
	}
}

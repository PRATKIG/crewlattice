package crew

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// Status is how a task ended.
type Status string

// A rejected task did not pass its review. A skipped one needed a task that did not finish.
const (
	Done     Status = "done"
	Rejected Status = "rejected"
	Failed   Status = "failed"
	Skipped  Status = "skipped"
)

// Outcome is the result of one task.
type Outcome struct {
	Task   string `json:"task"`
	Status Status `json:"status"`
	Output string `json:"output,omitempty"`
	Rounds int    `json:"rounds,omitempty"`
	Note   string `json:"note,omitempty"`
	Key    string `json:"key,omitempty"` // changes whenever anything the task depends on changes
	Reused bool   `json:"-"`
}

// Report holds every outcome and what the run cost.
type Report struct {
	Outcomes map[string]Outcome `json:"outcomes"`
	Calls    int                `json:"calls"`
	Tokens   int                `json:"tokens"`
}

// OK says if every task is done.
func (r *Report) OK() bool {
	for _, o := range r.Outcomes {
		if o.Status != Done {
			return false
		}
	}
	return true
}

// Budget is a limit shared by all agents. A call is counted before it is made, so it is never exceeded.
type Budget struct {
	MaxCalls, MaxTokens int
	mu                  sync.Mutex
	calls, tokens       int
}

func (b *Budget) ask(ctx context.Context, m Model, label, system, prompt string) (string, error) {
	b.mu.Lock()
	if b.calls >= b.MaxCalls || b.tokens >= b.MaxTokens {
		defer b.mu.Unlock()
		return "", fmt.Errorf("budget used up after %d calls and %d tokens", b.calls, b.tokens)
	}
	b.calls++
	b.mu.Unlock()
	text, tokens, err := m.Ask(ctx, label, system, prompt)
	b.mu.Lock()
	b.tokens += tokens
	b.mu.Unlock()
	return text, err
}

// Options tune a run. The zero value is ready to use.
type Options struct {
	Workers int           // tasks at the same time (default 4)
	Budget  *Budget       // default 50 calls and 200,000 tokens
	Earlier *Report       // finished tasks that did not change are taken from here
	OnEvent func(Outcome) // called once per task, never at the same time
}

func (o *Options) defaults() {
	if o.Workers < 1 {
		o.Workers = 4
	}
	if o.Budget == nil {
		o.Budget = &Budget{MaxCalls: 50, MaxTokens: 200_000}
	}
	if o.OnEvent == nil {
		o.OnEvent = func(Outcome) {}
	}
}

// Run starts every task as soon as the ones it needs are done. A failure only stops what depends on it.
func (t *Team) Run(ctx context.Context, model Model, options Options) *Report {
	options.defaults()
	report := &Report{Outcomes: map[string]Outcome{}}
	results, slots := make(chan Outcome), make(chan struct{}, options.Workers)
	waiting, running := append([]Task(nil), t.Tasks...), 0

	settle := func(o Outcome) {
		report.Outcomes[o.Task] = o
		options.OnEvent(o)
	}
	for len(waiting)+running > 0 {
		var later []Task
		settled := false
		for _, task := range waiting {
			state, inputs := t.ready(task, report)
			switch state {
			case "":
				later = append(later, task)
				continue
			case Skipped:
				settle(Outcome{Task: task.ID, Status: Skipped, Note: inputs[0]})
				settled = true
				continue
			}
			brief := t.brief(task, inputs)
			key := t.key(model, task, brief)
			if options.Earlier != nil {
				if old := options.Earlier.Outcomes[task.ID]; old.Status == Done && old.Key == key {
					old.Reused = true
					settle(old)
					settled = true
					continue
				}
			}
			running++
			go func() {
				slots <- struct{}{}
				outcome := t.work(ctx, model, options.Budget, task, brief)
				<-slots
				outcome.Task, outcome.Key = task.ID, key
				results <- outcome
			}()
		}
		waiting = later
		if !settled && running > 0 {
			settle(<-results)
			running--
		}
	}
	report.Calls, report.Tokens = options.Budget.calls, options.Budget.tokens
	return report
}

// ready returns Done with the results a task needs, Skipped with a reason, or nothing if it has to wait.
func (t *Team) ready(task Task, report *Report) (Status, []string) {
	var inputs []string
	for _, need := range task.Needs {
		outcome, ok := report.Outcomes[need]
		if !ok {
			return "", nil
		}
		if outcome.Status != Done {
			return Skipped, []string{"needs " + need}
		}
		inputs = append(inputs, fmt.Sprintf("<result task=%q>\n%s\n</result>", need, outcome.Output))
	}
	return Done, inputs
}

// brief is all an agent gets to see: the goal, its task and the results it needs.
func (t *Team) brief(task Task, inputs []string) string {
	parts := append([]string{"Goal of the team: " + t.Goal}, inputs...)
	return strings.Join(append(parts, "Your task: "+task.Do), "\n\n")
}

func (t *Team) key(model Model, task Task, brief string) string {
	reviewer := ""
	if task.Review != nil {
		reviewer = fmt.Sprint(*task.Review, t.Agents[task.Review.By])
	}
	facts, _ := json.Marshal([]string{model.Name(), task.Agent, t.Agents[task.Agent], brief, reviewer})
	return fmt.Sprintf("%x", sha256.Sum256(facts))[:16]
}

func (t *Team) work(ctx context.Context, model Model, budget *Budget, task Task, brief string) Outcome {
	system := fmt.Sprintf("You are the %s of a team. %s Reply with the result only.", task.Agent, t.Agents[task.Agent])
	rounds, prompt := 1, brief
	if task.Review != nil {
		rounds = task.Review.Rounds
	}
	var output, notes string
	for round := 1; round <= rounds; round++ {
		var err error
		output, err = budget.ask(ctx, model, fmt.Sprintf("%s:work:%d", task.ID, round), system, prompt)
		if err != nil {
			return Outcome{Status: Failed, Note: err.Error()}
		}
		if task.Review == nil {
			return Outcome{Status: Done, Output: output, Rounds: round}
		}
		by := task.Review.By
		reply, err := budget.ask(ctx, model, fmt.Sprintf("%s:review:%d", task.ID, round),
			fmt.Sprintf("You are the %s of a team. %s You review work you did not write.", by, t.Agents[by]),
			fmt.Sprintf("%s\n\nThe work to review:\n%s\n\nReply with JSON: {\"approve\": true or false, \"notes\": \"...\"}",
				brief, output))
		if err != nil {
			return Outcome{Status: Failed, Note: err.Error()}
		}
		var verdict struct {
			Approve bool   `json:"approve"`
			Notes   string `json:"notes"`
		}
		if err := findJSON(reply, &verdict); err != nil {
			verdict.Approve, verdict.Notes = false, "The review could not be read." // unclear means no
		}
		if notes = verdict.Notes; verdict.Approve {
			return Outcome{Status: Done, Output: output, Rounds: round, Note: notes}
		}
		prompt = fmt.Sprintf("%s\n\nYour last version:\n%s\n\nThe reviewer asks for changes:\n%s\n\nWrite a new version.",
			brief, output, notes)
	}
	return Outcome{Status: Rejected, Output: output, Rounds: rounds, Note: notes}
}

// findJSON reads the first JSON object in a reply that may have words around it.
func findJSON(text string, into any) error {
	last := errors.New("the reply has no JSON object in it")
	for at := strings.IndexByte(text, '{'); at >= 0; {
		var raw json.RawMessage
		if json.NewDecoder(strings.NewReader(text[at:])).Decode(&raw) == nil {
			return json.Unmarshal(raw, into)
		}
		next := strings.IndexByte(text[at+1:], '{')
		if next < 0 {
			break
		}
		at += next + 1
	}
	return last
}

// Plan lets a model split a goal into tasks. The plan is checked, and mistakes go back to the model.
func Plan(ctx context.Context, model Model, budget *Budget, goal string, agents map[string]string, tries int) (*Team, error) {
	crew, _ := json.MarshalIndent(agents, "", "  ")
	prompt := fmt.Sprintf("Goal: %s\n\nAgents:\n%s\n\nSplit the goal into tasks. Tasks that do not need each other run "+
		"at the same time. Reply with JSON: {\"tasks\": [{\"id\": \"short-name\", \"agent\": \"...\", \"do\": \"...\", "+
		"\"needs\": [\"ids\"], \"review\": {\"by\": \"another agent\"}}]}. \"needs\" and \"review\" are optional.", goal, crew)
	var problem error
	for try := 1; try <= tries; try++ {
		ask := prompt
		if problem != nil {
			ask += fmt.Sprintf("\n\nYour last plan did not work: %v. Send a corrected plan.", problem)
		}
		reply, err := budget.ask(ctx, model, fmt.Sprintf("plan:%d", try), "You plan work for a team of agents.", ask)
		if err != nil {
			return nil, err
		}
		team := &Team{}
		if problem = findJSON(reply, team); problem == nil {
			team.Goal, team.Agents = goal, agents // the model may not change these
			if problem = team.Check(); problem == nil {
				return team, nil
			}
		}
	}
	return nil, fmt.Errorf("no valid plan after %d tries: %w", tries, problem)
}

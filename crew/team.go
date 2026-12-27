// Package crew runs a team of AI agents as a graph of tasks.
package crew

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

// Review asks another agent to accept the work before anyone uses it.
type Review struct {
	By     string `json:"by"`
	Rounds int    `json:"rounds,omitempty"`
}

// Task is one piece of work for one agent.
type Task struct {
	ID     string   `json:"id"`
	Agent  string   `json:"agent"`
	Do     string   `json:"do"`
	Needs  []string `json:"needs,omitempty"`
	Review *Review  `json:"review,omitempty"`
}

// Team says who the agents are and what has to be done.
type Team struct {
	Goal   string            `json:"goal"`
	Agents map[string]string `json:"agents"`
	Tasks  []Task            `json:"tasks"`
}

// Load reads and checks a team file.
func Load(path string) (*Team, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse reads and checks a team. Unknown fields are refused, because they are usually typos.
func Parse(data []byte) (*Team, error) {
	var team Team
	reader := json.NewDecoder(strings.NewReader(string(data)))
	reader.DisallowUnknownFields()
	if err := reader.Decode(&team); err != nil {
		return nil, fmt.Errorf("cannot read the team: %w", err)
	}
	return &team, team.Check()
}

// Check finds mistakes before any model is called.
func (t *Team) Check() error {
	if t.Goal == "" || len(t.Tasks) == 0 {
		return errors.New("a team needs a goal and at least one task")
	}
	known := map[string]bool{}
	for i := range t.Tasks {
		task := &t.Tasks[i]
		if task.ID == "" || task.Do == "" {
			return fmt.Errorf("task %d needs an id and something to do", i+1)
		}
		if known[task.ID] {
			return fmt.Errorf("there are two tasks named %s", task.ID)
		}
		known[task.ID] = true
		if _, ok := t.Agents[task.Agent]; !ok {
			return fmt.Errorf("task %s: there is no agent named %q", task.ID, task.Agent)
		}
		if task.Review == nil {
			continue
		}
		if _, ok := t.Agents[task.Review.By]; !ok {
			return fmt.Errorf("task %s: there is no agent named %q", task.ID, task.Review.By)
		}
		if task.Review.By == task.Agent {
			return fmt.Errorf("task %s: %s cannot review their own work", task.ID, task.Agent)
		}
		if task.Review.Rounds < 1 {
			task.Review.Rounds = 2
		}
	}
	for _, task := range t.Tasks {
		for _, need := range task.Needs {
			if !known[need] {
				return fmt.Errorf("task %s needs %s, which does not exist", task.ID, need)
			}
		}
	}
	_, err := t.Waves()
	return err
}

// Waves groups tasks so that each group only needs the ones before it.
func (t *Team) Waves() ([][]string, error) {
	done, waves := map[string]bool{}, [][]string{}
	for len(done) < len(t.Tasks) {
		var ready []string
		for _, task := range t.Tasks {
			waiting := slices.ContainsFunc(task.Needs, func(n string) bool { return !done[n] })
			if !done[task.ID] && !waiting {
				ready = append(ready, task.ID)
			}
		}
		if ready == nil {
			return nil, fmt.Errorf("these tasks wait for each other: %s", strings.Join(t.cycle(done), " -> "))
		}
		for _, id := range ready {
			done[id] = true
		}
		waves = append(waves, ready)
	}
	return waves, nil
}

func (t *Team) cycle(done map[string]bool) []string {
	open := map[string]Task{}
	var path []string
	for _, task := range t.Tasks {
		if !done[task.ID] {
			open[task.ID] = task
			if path == nil {
				path = []string{task.ID}
			}
		}
	}
	for {
		needs := open[path[len(path)-1]].Needs
		next := needs[slices.IndexFunc(needs, func(n string) bool { return !done[n] })]
		if at := slices.Index(path, next); at >= 0 {
			return append(path[at:], next)
		}
		path = append(path, next)
	}
}

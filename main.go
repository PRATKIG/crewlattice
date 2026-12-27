// Crewlattice runs a team of AI agents as a graph of tasks.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/PRATKIG/crewlattice/crew"
)

const usage = `Usage: crewlattice <command> [options] team.json

  check   show the order of work and find mistakes
  run     do the work
  plan    let a model write the task list for a goal

Options for run and plan:`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ok, err := start(ctx, os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "crewlattice:", err)
		os.Exit(2)
	}
	if !ok {
		os.Exit(1)
	}
}

func start(ctx context.Context, args []string) (bool, error) {
	flags := flag.NewFlagSet("crewlattice", flag.ExitOnError)
	name := flags.String("model", "", "model name on the server")
	base := flags.String("base-url", "https://api.openai.com/v1", "any OpenAI-compatible server")
	replay := flags.String("replay", "", "use saved replies from this file in place of a live model")
	save := flags.String("save", "", "save results here, and reuse finished tasks next time")
	workers := flags.Int("workers", 4, "tasks at the same time")
	calls := flags.Int("calls", 50, "most model calls allowed")
	tokens := flags.Int("tokens", 200_000, "stop starting calls after this many tokens")
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, usage)
		flags.PrintDefaults()
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		flags.Usage()
		return false, errors.New("name a command")
	}
	command := args[0]
	if err := flags.Parse(args[1:]); err != nil {
		return false, err
	}
	if flags.NArg() != 1 {
		return false, errors.New("name one team file, after the options")
	}
	if command == "check" {
		return check(flags.Arg(0))
	}
	if (*name == "") == (*replay == "") {
		return false, errors.New("give either -model or -replay")
	}
	var model crew.Model = crew.ChatAPI{
		Model: *name, BaseURL: *base, Key: os.Getenv("OPENAI_API_KEY"), Retries: 3, Wait: time.Second}
	if *replay != "" {
		saved, err := crew.LoadReplay(*replay)
		if err != nil {
			return false, err
		}
		model = saved
	}
	budget := &crew.Budget{MaxCalls: *calls, MaxTokens: *tokens}
	switch command {
	case "run":
		return run(ctx, flags.Arg(0), *save, model, crew.Options{Workers: *workers, Budget: budget})
	case "plan":
		return plan(ctx, flags.Arg(0), model, budget)
	}
	return false, fmt.Errorf("there is no command %q", command)
}

func check(path string) (bool, error) {
	team, err := crew.Load(path)
	if err != nil {
		return false, err
	}
	agents := map[string]string{}
	for _, task := range team.Tasks {
		agents[task.ID] = task.Agent
	}
	waves, err := team.Waves()
	for i, wave := range waves {
		for j, id := range wave {
			wave[j] = fmt.Sprintf("%s (%s)", id, agents[id])
		}
		fmt.Printf("%d. %s\n", i+1, strings.Join(wave, ", "))
	}
	return err == nil, err
}

func run(ctx context.Context, path, save string, model crew.Model, options crew.Options) (bool, error) {
	team, err := crew.Load(path)
	if err != nil {
		return false, err
	}
	if data, err := os.ReadFile(save); save != "" && err == nil {
		options.Earlier = &crew.Report{}
		if err := json.Unmarshal(data, options.Earlier); err != nil {
			return false, fmt.Errorf("%s: %w", save, err)
		}
	}
	options.OnEvent = func(o crew.Outcome) {
		note := o.Note
		switch {
		case o.Reused:
			note = "unchanged, reused"
		case o.Status == crew.Done && o.Rounds > 1:
			note = fmt.Sprintf("approved in round %d", o.Rounds)
		case o.Status == crew.Done:
			note = ""
		}
		fmt.Println(strings.TrimRight(fmt.Sprintf("  %-9s%-14s%s", o.Status, o.Task, note), " "))
	}
	report := team.Run(ctx, model, options)
	if save != "" {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return false, err
		}
		if err := os.WriteFile(save, append(data, '\n'), 0o644); err != nil {
			return false, err
		}
	}
	used := map[string]bool{}
	for _, task := range team.Tasks {
		for _, need := range task.Needs {
			used[need] = true
		}
	}
	for _, task := range team.Tasks {
		if o := report.Outcomes[task.ID]; !used[task.ID] && o.Status == crew.Done {
			fmt.Printf("\n--- %s ---\n%s\n", task.ID, o.Output)
		}
	}
	fmt.Printf("\n%d model calls, %d tokens\n", report.Calls, report.Tokens)
	return report.OK(), nil
}

func plan(ctx context.Context, path string, model crew.Model, budget *crew.Budget) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	var draft crew.Team
	if err := json.Unmarshal(data, &draft); err != nil {
		return false, err
	}
	team, err := crew.Plan(ctx, model, budget, draft.Goal, draft.Agents, 3)
	if err != nil {
		return false, err
	}
	out, err := json.MarshalIndent(team, "", "  ")
	fmt.Println(string(out))
	return err == nil, err
}

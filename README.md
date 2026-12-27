<p align="center"><img src="assets/logo.svg" width="88" alt="Crewlattice logo"></p>
<h1 align="center">Crewlattice</h1>
<p align="center"><b>Runs a team of AI agents in parallel with reviews and a shared budget</b></p>
<p align="center">
  <a href="https://github.com/PRATKIG/crewlattice/actions/workflows/tests.yml"><img src="https://github.com/PRATKIG/crewlattice/actions/workflows/tests.yml/badge.svg" alt="Tests"></a>
</p>

**Crewlattice is a free, open-source multi-agent orchestrator written in Go.** You describe agents and tasks in one JSON file. It works out what can run at the same time, passes results along, lets one agent review another, and stops when the shared budget is used up.

## Quick answers

| Question | Answer |
|---|---|
| **What is Crewlattice?** | A free command-line tool and library that runs a team of AI agents in parallel with reviews and a shared budget |
| **Who is it for?** | Teams that split work between several AI agents and want it fast, repeatable and within budget |
| **What do I give it?** | A JSON file with a goal, agents and tasks |
| **What do I get?** | The result of each task, what was rejected or skipped and why, and the total cost in calls and tokens |
| **What does it need?** | Nothing but the binary. To build it yourself: Go 1.25 or newer |
| **Does it cost anything?** | No. It is open source under the MIT license |

**Jump to:** [Why it exists](#why-it-exists) · [Install](#install) · [Examples](#examples) · [How it works](#how-it-works) · [Limits](#limits) · [FAQ](#faq)

## Why it exists

One agent with a long to-do list loses track. You can split the work between several agents with one clear job each, but then someone has to organise them: who waits for whom, who checks the work, and what happens if one fails?

Letting agents talk until they agree is slow and hard to repeat. Crewlattice uses a graph. Each agent sees only the results it needs, tasks that do not depend on each other run at once, and a failure stops only its own branch.

## Install

```bash
go install github.com/PRATKIG/crewlattice@latest
```

Or download a ready binary for Linux, macOS or Windows from the [releases page](https://github.com/PRATKIG/crewlattice/releases). It has no dependencies.

## Examples

The files used here are in the [`examples`](examples) folder.

### Check the order of work

This finds missing agents, circular dependencies and typos before any model is called.

```console
$ crewlattice check examples/launch.json
1. facts (researcher), rivals (analyst)
2. draft (writer)
3. title (writer)
```

### Run the team

The replies are recorded, so this needs no API key. The editor rejects the first draft and the writer fixes it.

```console
$ crewlattice run -replay examples/replies.json -save results.json examples/launch.json
  done     rivals
  done     facts
  done     draft         approved in round 2
  done     title

--- title ---
A 620 g kettle that folds flat

7 model calls, 860 tokens
```

### Change one thing, rerun one thing

With `-save`, finished tasks are reused as long as nothing they depend on has changed. The second run makes no model calls.

```console
$ crewlattice run -replay examples/replies.json -save results.json examples/launch.json
  done     facts         unchanged, reused
  done     rivals        unchanged, reused
  done     draft         unchanged, reused
  done     title         unchanged, reused

--- title ---
A 620 g kettle that folds flat

0 model calls, 0 tokens
```

### Use a live model

Any OpenAI-compatible server works. `plan` lets the model write the task list for a goal, and sends its mistakes back until the plan is valid.

```bash
crewlattice run -model qwen3:8b -base-url http://localhost:11434/v1 -calls 30 examples/launch.json
crewlattice plan -model qwen3:8b -base-url http://localhost:11434/v1 goal.json
```

### Use it from Go

A model is an interface with two methods, so you can plug in your own client or a fake one for tests.

```go
package main

import (
	"context"
	"fmt"

	"github.com/PRATKIG/crewlattice/crew"
)

type echo struct{}

func (echo) Name() string { return "echo" }
func (echo) Ask(_ context.Context, label, _, _ string) (string, int, error) {
	return "result of " + label, 10, nil
}

func main() {
	team, err := crew.Parse([]byte(`{"goal": "Sell tea", "agents": {"writer": "Writes short texts."},
		"tasks": [{"id": "slogan", "agent": "writer", "do": "Write a slogan."}]}`))
	if err != nil {
		panic(err)
	}
	report := team.Run(context.Background(), echo{}, crew.Options{})
	fmt.Println(report.Outcomes["slogan"].Output, report.Calls)
}
```

Prints:

```text
result of slogan:work:1 1
```

## How it works

- Tasks form a graph. A task starts the moment everything it needs is done, in its own goroutine.
- An agent sees the goal, its task and the results it needs. Nothing else, which keeps prompts small.
- A reviewer answers with JSON. Anything unclear counts as a no.
- A call is counted before it is made, so parallel agents never go over the call limit.
- Every result has a fingerprint of its inputs. If the fingerprint is unchanged, the old result is reused.

## Limits

- Agents work with text. To give one tools, wrap it in your own `Model`.
- The token limit stops new calls, but calls that already run are not cut off.
- The quality of a review depends on the reviewing model.

## FAQ

### What is multi-agent orchestration?

Deciding which AI agent does what, in which order, and what happens with the results.

### Why is it written in Go?

Running many slow network calls at once is what goroutines are good at, and the result is one binary with nothing else to install. The tests run with Go's race detector.

### How do agents review each other?

Add `"review": {"by": "editor", "rounds": 2}` to a task. The editor approves or sends notes, and the writer tries again. An agent cannot review its own work.

### What happens if one agent fails?

Tasks that need it are skipped with a reason. All other branches finish normally.

### How do I control the cost?

`-calls` and `-tokens` limit the whole team together, not each agent alone.

### Does it work with local models?

Yes, with every server that has an OpenAI-compatible API, such as Ollama or vLLM.

## Related work

[CrewAI](https://github.com/crewAIInc/crewAI) (MIT) is a widely used framework for role-based agent teams in Python. Crewlattice covers the task graph in a single Go binary.

## More free tools

- [Loopwright](https://github.com/PRATKIG/loopwright) runs an AI agent loop that knows when to stop
- [Stategrove](https://github.com/PRATKIG/stategrove) runs AI workflows as state machines you can pause and resume
- [Pacebench](https://github.com/PRATKIG/pacebench) measures how fast a language model server is under load

Found a bug or missing something? [Open an issue](https://github.com/PRATKIG/crewlattice/issues).

## About the author

Hi, I'm Prateek. I founded [SettleBuddy](https://settlebuddy.io), one AI app for your whole move to a new country. It covers visas, housing, learning the language and settling in.

Made by **Prateek Singh** ([Instagram](https://www.instagram.com/yours_trulyprateek/)), founder of **SettleBuddy** ([settlebuddy.io](https://settlebuddy.io))

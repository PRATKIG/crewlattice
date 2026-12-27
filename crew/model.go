package crew

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Model answers prompts. The label says what the call is for, such as "draft:review:1".
type Model interface {
	Name() string
	Ask(ctx context.Context, label, system, prompt string) (text string, tokens int, err error)
}

// ChatAPI talks to any server with an OpenAI-compatible /chat/completions endpoint.
type ChatAPI struct {
	Model, BaseURL, Key string
	Retries             int
	Wait                time.Duration // before the first retry, then doubled each time
}

// Name returns the model name.
func (c ChatAPI) Name() string { return c.Model }

// Ask sends one prompt. It tries again when the server is busy.
func (c ChatAPI) Ask(ctx context.Context, _, system, prompt string) (string, int, error) {
	body, err := json.Marshal(map[string]any{"model": c.Model, "messages": []map[string]string{
		{"role": "system", "content": system}, {"role": "user", "content": prompt}}})
	if err != nil {
		return "", 0, err
	}
	for try, wait := 0, c.Wait; ; try, wait = try+1, wait*2 {
		text, tokens, again, err := c.once(ctx, body)
		if err == nil || !again || try >= c.Retries {
			return text, tokens, err
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return "", 0, ctx.Err()
		}
	}
}

func (c ChatAPI) once(ctx context.Context, body []byte) (text string, tokens int, again bool, err error) {
	url := strings.TrimRight(c.BaseURL, "/") + "/chat/completions"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", 0, false, err
	}
	request.Header.Set("Content-Type", "application/json")
	if c.Key != "" {
		request.Header.Set("Authorization", "Bearer "+c.Key)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", 0, ctx.Err() == nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return "", 0, true, err
	}
	if response.StatusCode != http.StatusOK {
		busy := response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500
		return "", 0, busy, fmt.Errorf("HTTP %d: %.300s", response.StatusCode, data)
	}
	var answer struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			Total int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &answer); err != nil || len(answer.Choices) == 0 {
		return "", 0, false, errors.New("the server's answer has no text in it")
	}
	return answer.Choices[0].Message.Content, answer.Usage.Total, false, nil
}

// Replay plays back saved replies by label, for tests and demos.
type Replay struct {
	name    string
	replies map[string]json.RawMessage
}

// LoadReplay reads a JSON object of label to reply. A reply is text or an object.
func LoadReplay(path string) (*Replay, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	replay := &Replay{name: "replay"}
	return replay, json.Unmarshal(data, &replay.replies)
}

// Name returns "replay".
func (r *Replay) Name() string { return r.name }

// Ask returns the saved reply for this label. Tokens are estimated at four characters each.
func (r *Replay) Ask(_ context.Context, label, system, prompt string) (string, int, error) {
	raw, ok := r.replies[label]
	if !ok {
		return "", 0, fmt.Errorf("the recording has no reply for %s", label)
	}
	text := string(raw)
	if raw[0] == '"' {
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", 0, err
		}
	}
	return text, (len(system) + len(prompt) + len(text)) / 4, nil
}

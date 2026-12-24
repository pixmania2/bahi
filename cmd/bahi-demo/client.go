package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

// client calls the Bahi API and prints one line per request.
type client struct {
	base string // http://host:port
	key  string // API key; never printed
	out  io.Writer
}

// reply is the part of an answer the scenario looks at.
type reply struct {
	status   int
	replayed bool
	problem  string // slug of the problem type, "" on success
	detail   string
}

// uuidPattern finds the ids in a path, which are only noise on a screen.
var uuidPattern = regexp.MustCompile(`[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`)

// send makes one request and prints nothing. The answer to a successful
// request is decoded into the value into points to, unless it is nil.
func (c *client) send(ctx context.Context, method, path, idempotencyKey string, body, into any) (reply, error) {
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return reply{}, err
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, payload)
	if err != nil {
		return reply{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return reply{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return reply{}, fmt.Errorf("%s %s: read the answer: %w", method, path, err)
	}

	r := reply{status: resp.StatusCode, replayed: resp.Header.Get("Idempotent-Replayed") == "true"}
	if r.status >= 400 {
		var p struct{ Type, Detail string }
		if err := json.Unmarshal(raw, &p); err != nil {
			return r, fmt.Errorf("%s %s: status %d without a problem body: %w", method, path, r.status, err)
		}
		r.problem, r.detail = strings.TrimPrefix(p.Type, "urn:bahi:problem:"), p.Detail
		return r, nil
	}
	if into != nil {
		if err := json.Unmarshal(raw, into); err != nil {
			return r, fmt.Errorf("%s %s: decode the answer: %w", method, path, err)
		}
	}
	return r, nil
}

// do sends a request that must succeed with status want, and prints it.
func (c *client) do(ctx context.Context, want int, method, path, idempotencyKey string, body, into any, note string) (reply, error) {
	r, err := c.send(ctx, method, path, idempotencyKey, body, into)
	if err != nil {
		return r, err
	}
	if r.status != want {
		return r, unexpected(method, path, r, fmt.Sprint(want))
	}
	if r.replayed {
		note += "  [Idempotent-Replayed: true]"
	}
	c.print(r.status, method, path, note)
	return r, nil
}

// refused sends a request that must fail with 409 and the given problem,
// and prints it.
func (c *client) refused(ctx context.Context, problem, method, path, idempotencyKey string, body any, note string) error {
	r, err := c.send(ctx, method, path, idempotencyKey, body, nil)
	if err != nil {
		return err
	}
	if r.status != http.StatusConflict || r.problem != problem {
		return unexpected(method, path, r, "409 "+problem)
	}
	c.print(r.status, method, path, note+"  ["+problem+"]")
	return nil
}

func (c *client) print(status int, method, path, note string) {
	path, _, _ = strings.Cut(path, "?")
	_, _ = fmt.Fprintf(c.out, "  %d  %-4s %-28s %s\n", status, method, uuidPattern.ReplaceAllString(path, "{id}"), note)
}

func unexpected(method, path string, r reply, want string) error {
	return fmt.Errorf("%s %s: got %s, want %s", method, path,
		strings.TrimSpace(fmt.Sprintf("%d %s %s", r.status, r.problem, r.detail)), want)
}

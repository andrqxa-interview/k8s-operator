package provisioner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// Dial times out first: a failed dial proves that nothing was sent.
	dialTimeout    = 3 * time.Second
	requestTimeout = 10 * time.Second
	maxReplyBytes  = 1 << 12
)

var (
	// Certainly nothing was created; any other Create error means "unknown".
	ErrNotProcessed = errors.New("request was not processed")
	ErrNotFound     = errors.New("no such database")
)

type State string

const (
	StateProvisioning State = "PROVISIONING"
	StateReady        State = "READY"
	StateFailed       State = "FAILED"
)

type Database struct {
	State    State  `json:"state"`
	Endpoint string `json:"endpoint"`
}

type Client struct {
	baseURL string
	http    *http.Client
}

func New(baseURL string) (*Client, error) {
	// A bad URL would otherwise leave every create "unknown".
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("provisioning API URL %q is not an http(s) URL", baseURL)
	}
	return &Client{baseURL: strings.TrimRight(baseURL, "/"), http: &http.Client{
		Timeout: requestTimeout,
		// Following a 307 would send the POST twice.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext: (&net.Dialer{Timeout: dialTimeout}).DialContext,
			// A POST on a stale connection fails with an unknown outcome.
			DisableKeepAlives: true,
		},
	}}, nil
}

func (c *Client) Create(ctx context.Context, name, engine string, sizeGB int) (string, error) {
	// Cannot fail: only strings and an int.
	body, _ := json.Marshal(struct {
		Name   string `json:"name"`
		Engine string `json:"engine"`
		SizeGB int    `json:"sizeGB"`
	}{name, engine, sizeGB})

	answer, err := c.send(ctx, http.MethodPost, "/databases", body)
	if err != nil {
		var opErr *net.OpError
		if errors.As(err, &opErr) && opErr.Op == "dial" {
			return "", fmt.Errorf("%w: %w", ErrNotProcessed, err)
		}
		return "", err
	}
	switch answer.status {
	case http.StatusCreated:
		var created struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(answer.body, &created); err != nil || created.ID == "" {
			return "", fmt.Errorf("provisioning API reported a new database but no usable ID: %q", answer.body)
		}
		return created.ID, nil
	case http.StatusServiceUnavailable, http.StatusBadRequest:
		return "", fmt.Errorf("%w: %w", ErrNotProcessed, answer.failure())
	}
	return "", answer.failure()
}

func (c *Client) Get(ctx context.Context, id string) (Database, error) {
	answer, err := c.sendByID(ctx, http.MethodGet, id)
	if err != nil {
		return Database{}, err
	}
	if answer.noSuchDatabase() {
		return Database{}, ErrNotFound
	}
	switch answer.status {
	case http.StatusOK:
		var db Database
		if err := json.Unmarshal(answer.body, &db); err != nil {
			return Database{}, fmt.Errorf("provisioning API sent an unreadable database: %w", err)
		}
		return db, nil
	}
	return Database{}, answer.failure()
}

func (c *Client) Delete(ctx context.Context, id string) error {
	answer, err := c.sendByID(ctx, http.MethodDelete, id)
	if err != nil {
		return err
	}
	if answer.status == http.StatusNoContent || answer.noSuchDatabase() {
		return nil
	}
	return answer.failure()
}

type reply struct {
	status int
	body   []byte
}

// apiError is empty unless the body is the API's own error reply.
func (r reply) apiError() string {
	var failure struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(r.body, &failure)
	return failure.Error
}

// A router's 404 must not pass for a missing database: Delete would orphan it.
func (r reply) noSuchDatabase() bool {
	return r.status == http.StatusNotFound && r.apiError() != ""
}

func (r reply) failure() error {
	message := r.apiError()
	if message == "" {
		message = http.StatusText(r.status)
	}
	return fmt.Errorf("provisioning API answered %d: %s", r.status, message)
}

func (c *Client) sendByID(ctx context.Context, method, id string) (reply, error) {
	if id == "" {
		return reply{}, errors.New("database ID is empty")
	}
	// A human can type the ID into the status.
	return c.send(ctx, method, "/databases/"+url.PathEscape(id), nil)
}

func (c *Client) send(ctx context.Context, method, path string, body []byte) (reply, error) {
	// Cannot fail: New checked the URL and the ID is escaped.
	req, _ := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return reply{}, err
	}
	defer resp.Body.Close()
	// The status decides what happened; a cut-off body fails to decode later.
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes))
	return reply{resp.StatusCode, data}, nil
}

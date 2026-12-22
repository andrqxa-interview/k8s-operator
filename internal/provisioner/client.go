// Package provisioner is the HTTP client of the database provisioning API.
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
	// The dial timeout is the shorter one, so that an unreachable API fails while
	// dialling, which proves that nothing was sent.
	dialTimeout    = 3 * time.Second
	requestTimeout = 10 * time.Second
	maxReplyBytes  = 1 << 16
)

var (
	// ErrNotProcessed means a create request certainly created nothing. Every other
	// error of Create leaves the outcome unknown.
	ErrNotProcessed = errors.New("request was not processed")
)

// Client calls the provisioning API.
type Client struct {
	baseURL string
	http    *http.Client
}

// New returns a client of the API at baseURL.
func New(baseURL string) (*Client, error) {
	// A URL that cannot be requested would otherwise leave every create "unknown".
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("provisioning API URL %q is not an http(s) URL", baseURL)
	}
	return &Client{baseURL: strings.TrimRight(baseURL, "/"), http: &http.Client{
		Timeout: requestTimeout,
		// Following a 307 would send the POST a second time.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext: (&net.Dialer{Timeout: dialTimeout}).DialContext,
			// A POST on a connection the server has just closed fails with an
			// outcome we could not tell.
			DisableKeepAlives: true,
		},
	}}, nil
}

// Create asks for a new database and returns its ID. It sends at most one POST.
func (c *Client) Create(ctx context.Context, name, engine string, sizeGB int) (string, error) {
	// Marshalling strings and an int cannot fail.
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

// reply is an answer of the API, whatever its status.
type reply struct {
	status int
	body   []byte
}

func (r reply) failure() error {
	var failure struct {
		Error string `json:"error"`
	}
	// A body that is not the API's JSON leaves Error empty.
	_ = json.Unmarshal(r.body, &failure)
	if failure.Error == "" {
		failure.Error = http.StatusText(r.status)
	}
	return fmt.Errorf("provisioning API answered %d: %s", r.status, failure.Error)
}

func (c *Client) send(ctx context.Context, method, path string, body []byte) (reply, error) {
	// Cannot fail: New checked the URL, the method is a constant.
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

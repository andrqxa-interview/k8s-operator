package provisioner_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"managed-database-operator/internal/provisioner"
)

var ctx = context.Background()

// serve starts an API that answers every request with handler and returns a client for it.
func serve(t *testing.T, handler http.HandlerFunc) *provisioner.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return newClient(t, server.URL)
}

func newClient(t *testing.T, url string) *provisioner.Client {
	t.Helper()
	client, err := provisioner.New(url)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func unreachable(t *testing.T) *provisioner.Client {
	t.Helper()
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	return newClient(t, server.URL)
}

func answer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func TestCreateSendsOnePlainPostAndReturnsTheID(t *testing.T) {
	client := serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/databases" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		if want := `{"name":"ns-orders-uid","engine":"postgres","sizeGB":20}`; string(body) != want {
			t.Errorf("got body %s", body)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("got content type %q", got)
		}
		if _, ok := r.Header["Idempotency-Key"]; ok {
			t.Error("Idempotency-Key makes net/http resend a POST")
		}
		if !r.Close {
			t.Error("connection is kept alive")
		}
		answer(http.StatusCreated, `{"id":"db-1","state":"PROVISIONING"}`)(w, r)
	})

	id, err := client.Create(ctx, "ns-orders-uid", "postgres", 20)

	if err != nil || id != "db-1" {
		t.Fatalf("got id %q, error %v", id, err)
	}
}

func TestCreateNotProcessed(t *testing.T) {
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusBadRequest} {
		client := serve(t, answer(status, `{"error":"try again later"}`))

		id, err := client.Create(ctx, "n", "postgres", 1)

		if id != "" || !errors.Is(err, provisioner.ErrNotProcessed) {
			t.Fatalf("%d: got id %q, error %v", status, id, err)
		}
		if !strings.Contains(err.Error(), "try again later") {
			t.Errorf("%d: the API message is lost: %v", status, err)
		}
	}
}

func TestCreateNotProcessedWhenTheAPICannotBeDialled(t *testing.T) {
	_, err := unreachable(t).Create(ctx, "n", "postgres", 1)

	if !errors.Is(err, provisioner.ErrNotProcessed) || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("got error %v", err)
	}
}

func TestCreateOutcomeUnknown(t *testing.T) {
	redirect := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/databases", http.StatusTemporaryRedirect)
	}
	drop := func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
	release := make(chan struct{})
	hang := func(http.ResponseWriter, *http.Request) { <-release }

	cases := map[string]struct {
		handler http.HandlerFunc
		message string
	}{
		"lost response":        {answer(500, `{"error":"internal error"}`), "internal error"},
		"error without a body": {answer(502, ""), "Bad Gateway"},
		"unexpected success":   {answer(200, `{"id":"db-1"}`), "200"},
		"redirect":             {redirect, "307"},
		"dropped connection":   {drop, "EOF"},
		"timeout":              {hang, "deadline"},
		"broken body":          {answer(201, `{"id":"db-1`), "no usable ID"},
		"empty ID":             {answer(201, `{"id":""}`), "no usable ID"},
		"no ID":                {answer(201, `{}`), "no usable ID"},
		"ID of a wrong type":   {answer(201, `{"id":1}`), "no usable ID"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			client := serve(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				c.handler(w, r)
			})
			if name == "timeout" {
				t.Cleanup(func() { close(release) })
			}
			short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
			defer cancel()

			id, err := client.Create(short, "n", "postgres", 1)

			if id != "" || err == nil || errors.Is(err, provisioner.ErrNotProcessed) {
				t.Fatalf("got id %q, error %v", id, err)
			}
			if !strings.Contains(err.Error(), c.message) {
				t.Errorf("got error %v, want it to mention %q", err, c.message)
			}
			if got := requests.Load(); got != 1 {
				t.Errorf("server got %d requests", got)
			}
		})
	}
}

func TestNewAcceptsOnlyAnHTTPURL(t *testing.T) {
	for _, url := range []string{"", "localhost:8080", "ftp://host", "http://", "http://[::1"} {
		if client, err := provisioner.New(url); err == nil || client != nil {
			t.Errorf("%q: got %v, error %v", url, client, err)
		}
	}
	for _, url := range []string{"http://host:8080", "https://host"} {
		if _, err := provisioner.New(url); err != nil {
			t.Errorf("%q: %v", url, err)
		}
	}
}

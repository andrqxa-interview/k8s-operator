package provisioner_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"managed-database-operator/internal/provisioner"
)

var ctx = context.Background()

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

func TestCreateReadsTheIDFromALargeReply(t *testing.T) {
	client := serve(t, answer(201, `{"id":"db-1","engine":"`+strings.Repeat("x", 1<<20-100)+`"}`))

	id, err := client.Create(ctx, "n", "postgres", 1)

	if err != nil || id != "db-1" {
		t.Fatalf("got id %q, error %.100v", id, err)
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
	reset := func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.(*net.TCPConn).SetLinger(0)
		_ = conn.Close()
	}
	release := make(chan struct{})
	hang := func(http.ResponseWriter, *http.Request) { <-release }

	cases := map[string]struct {
		handler http.HandlerFunc
		message string
	}{
		"lost response":        {answer(500, `{"error":"internal error"}`), "internal error"},
		"error without a body": {answer(502, ""), "Bad Gateway"},
		"gateway timeout":      {answer(504, ""), "504"},
		"too many requests":    {answer(429, ""), "429"},
		"conflict":             {answer(409, ""), "409"},
		"connection reset":     {reset, "connection reset"},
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

func TestGetReturnsTheDatabase(t *testing.T) {
	client := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/databases/db-1" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		answer(200, `{"id":"db-1","state":"READY","endpoint":"db-1.db.internal:5432"}`)(w, r)
	})

	got, err := client.Get(ctx, "db-1")

	want := provisioner.Database{State: provisioner.StateReady, Endpoint: "db-1.db.internal:5432"}
	if err != nil || got != want {
		t.Fatalf("got %+v, error %v", got, err)
	}
}

func TestGetTellsAMissingDatabaseFromAFailure(t *testing.T) {
	cases := map[string]struct {
		client  *provisioner.Client
		missing bool
	}{
		"not found":   {serve(t, answer(404, `{"error":"no such database"}`)), true},
		"unavailable": {serve(t, answer(503, `{"error":"later"}`)), false},
		"broken body": {serve(t, answer(200, `{`)), false},
		"unreachable": {unreachable(t), false},
	}
	for name, c := range cases {
		got, err := c.client.Get(ctx, "db-1")

		if err == nil || errors.Is(err, provisioner.ErrNotFound) != c.missing {
			t.Errorf("%s: got error %v", name, err)
		}
		if got != (provisioner.Database{}) {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

func TestDelete(t *testing.T) {
	cases := []struct {
		status  int
		body    string
		deleted bool
	}{
		{204, "", true},
		{404, `{"error":"no such database"}`, true},
		{200, "", false},
		{500, "", false},
		{503, `{"error":"later"}`, false},
	}
	for _, c := range cases {
		client := serve(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodDelete || r.URL.Path != "/databases/db-1" {
				t.Errorf("got %s %s", r.Method, r.URL.Path)
			}
			answer(c.status, c.body)(w, r)
		})

		if err := client.Delete(ctx, "db-1"); (err == nil) != c.deleted {
			t.Errorf("%d: got error %v", c.status, err)
		}
	}
	if err := unreachable(t).Delete(ctx, "db-1"); err == nil {
		t.Error("unreachable API reported as deleted")
	}
}

func TestForeign404IsNotAMissingDatabase(t *testing.T) {
	for _, body := range []string{"404 page not found\n", "", `{}`, `{"error":""}`} {
		client := serve(t, answer(404, body))

		if err := client.Delete(ctx, "db-1"); err == nil {
			t.Errorf("%q: Delete reported success", body)
		}
		if _, err := client.Get(ctx, "db-1"); err == nil || errors.Is(err, provisioner.ErrNotFound) {
			t.Errorf("%q: Get got error %v", body, err)
		}
	}
}

func TestIDCannotLeaveItsPathSegment(t *testing.T) {
	var path string
	client := serve(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.EscapedPath()
		w.WriteHeader(204)
	})

	if err := client.Delete(ctx, "../_debug/databases?x"); err != nil {
		t.Fatal(err)
	}
	if want := "/databases/..%2F_debug%2Fdatabases%3Fx"; path != want {
		t.Fatalf("got path %s", path)
	}
}

func TestEmptyIDIsNeverSent(t *testing.T) {
	client := serve(t, func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("got %s %s", r.Method, r.URL.Path)
	})

	if _, err := client.Get(ctx, ""); err == nil || errors.Is(err, provisioner.ErrNotFound) {
		t.Errorf("Get: got error %v", err)
	}
	if err := client.Delete(ctx, ""); err == nil {
		t.Error("Delete reported success")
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

func TestBaseURLMayEndWithASlash(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/databases/db-1" {
			t.Errorf("got path %s", r.URL.Path)
		}
		w.WriteHeader(204)
	}))
	t.Cleanup(server.Close)

	if err := newClient(t, server.URL+"/").Delete(ctx, "db-1"); err != nil {
		t.Fatal(err)
	}
}

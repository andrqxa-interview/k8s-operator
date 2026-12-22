package controller

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"managed-database-operator/api/v1alpha1"
	"managed-database-operator/internal/provisioner"
)

var (
	marked = metav1.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	now    = metav1.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
)

func resource(status v1alpha1.ManagedDatabaseStatus) *v1alpha1.ManagedDatabase {
	return &v1alpha1.ManagedDatabase{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "orders", UID: "1234-abcd"},
		Status:     status,
	}
}

func TestChooseAction(t *testing.T) {
	tests := []struct {
		deleting bool
		id       string
		marker   *metav1.Time
		want     action
	}{
		{false, "", nil, actionCreate},
		{false, "", &marked, actionNeedsHuman},
		{false, "db-1", nil, actionObserve},
		{false, "db-1", &marked, actionObserve},
		{true, "", nil, actionRelease},
		{true, "", &marked, actionNeedsHuman},
		{true, "db-1", nil, actionDelete},
		{true, "db-1", &marked, actionDelete},
	}
	for _, tt := range tests {
		db := resource(v1alpha1.ManagedDatabaseStatus{DatabaseID: tt.id, CreateAttemptedAt: tt.marker})
		if tt.deleting {
			db.DeletionTimestamp = &now
		}
		if got := chooseAction(db); got != tt.want {
			t.Errorf("deleting=%v id=%q marked=%v: action %d, want %d", tt.deleting, tt.id, tt.marker != nil, got, tt.want)
		}
	}
}

// stale has every field set, so a transition that forgets one is caught.
func stale() v1alpha1.ManagedDatabaseStatus {
	at := marked
	return v1alpha1.ManagedDatabaseStatus{
		State:             v1alpha1.StateReady,
		Message:           "old message",
		Endpoint:          "old:5432",
		DatabaseID:        "db-1",
		CreateAttemptedAt: &at,
	}
}

func TestTransitions(t *testing.T) {
	type status = v1alpha1.ManagedDatabaseStatus
	observe := func(state provisioner.State, endpoint string) func(status) status {
		return func(s status) status {
			return observed(s, provisioner.Database{State: state, Endpoint: endpoint})
		}
	}
	tests := []struct {
		name     string
		apply    func(status) status
		state    v1alpha1.State
		message  []string
		endpoint string
		id       string
		marker   *metav1.Time
	}{
		{"attempt started", func(s status) status { return attemptStarted(s, now) },
			v1alpha1.StateProvisioning, nil, "", "db-1", &now},
		{"created", func(s status) status { return created(s, "db-2") },
			v1alpha1.StateProvisioning, nil, "", "db-2", &marked},
		{"not processed", func(s status) status { return notProcessed(s, errors.New("answered 503")) },
			v1alpha1.StateProvisioning, []string{"answered 503"}, "", "db-1", nil},
		{"provisioning", observe(provisioner.StateProvisioning, "new:5432"),
			v1alpha1.StateProvisioning, nil, "", "db-1", &marked},
		{"ready", observe(provisioner.StateReady, "new:5432"),
			v1alpha1.StateReady, nil, "new:5432", "db-1", &marked},
		{"ready without endpoint", observe(provisioner.StateReady, ""),
			v1alpha1.StateUnknown, []string{"without an endpoint"}, "", "db-1", &marked},
		{"failed", observe(provisioner.StateFailed, "new:5432"),
			v1alpha1.StateFailed, []string{"not created automatically"}, "", "db-1", &marked},
		{"unsupported state", observe("PAUSED", "new:5432"),
			v1alpha1.StateUnknown, []string{`"PAUSED"`}, "", "db-1", &marked},
		{"empty state", observe("", "new:5432"),
			v1alpha1.StateUnknown, []string{`""`}, "", "db-1", &marked},
		{"gone", gone,
			v1alpha1.StateFailed, []string{"no longer exists", "not created automatically"}, "", "db-1", &marked},
		{"delete failed", func(s status) status { return deleteFailed(s, errors.New("answered 500")) },
			v1alpha1.StateDeleting, []string{"answered 500"}, "", "db-1", &marked},
		{"needs human", func(s status) status { return needsHuman(resource(s)) },
			v1alpha1.StateUnknown,
			[]string{`"shop-orders-1234-abcd"`, "set status.databaseID", "remove status.createAttemptedAt"},
			"", "db-1", &marked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := stale()
			got := tt.apply(in)
			if !reflect.DeepEqual(in, stale()) {
				t.Errorf("input changed to %+v", in)
			}
			want := status{State: tt.state, Message: got.Message, Endpoint: tt.endpoint,
				DatabaseID: tt.id, CreateAttemptedAt: tt.marker}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got %+v, want %+v", got, want)
			}
			if tt.message == nil && got.Message != "" {
				t.Errorf("message %q, want none", got.Message)
			}
			if strings.Contains(got.Message, "old message") {
				t.Errorf("old message survived in %q", got.Message)
			}
			if again := needsHuman(resource(got)); tt.name == "needs human" && !reflect.DeepEqual(again, got) {
				t.Errorf("repeated needsHuman changed %+v to %+v", got, again)
			}
			for _, part := range tt.message {
				if !strings.Contains(got.Message, part) {
					t.Errorf("message %q lacks %q", got.Message, part)
				}
			}
		})
	}
}

func TestMessageIsLimited(t *testing.T) {
	tests := []struct {
		name, message string
		want          int
	}{
		{"at the limit", strings.Repeat("a", 1024), 1024},
		{"over the limit", strings.Repeat("a", 1<<20), 1024},
		{"cut inside a rune", "a" + strings.Repeat("é", 1024), 1023},
	}
	for _, tt := range tests {
		got := notProcessed(v1alpha1.ManagedDatabaseStatus{}, errors.New(tt.message)).Message
		if len(got) != tt.want || !utf8.ValidString(got) || !strings.HasPrefix(tt.message, got) {
			t.Errorf("%s: %d bytes, valid=%v, want %d", tt.name, len(got), utf8.ValidString(got), tt.want)
		}
	}
}

func TestRecheckAfter(t *testing.T) {
	want := map[v1alpha1.State]time.Duration{
		v1alpha1.StateProvisioning: 5 * time.Second,
		v1alpha1.StateReady:        time.Minute,
		v1alpha1.StateFailed:       time.Minute,
		v1alpha1.StateUnknown:      time.Minute,
		v1alpha1.StateDeleting:     time.Minute,
	}
	for state, delay := range want {
		if got := recheckAfter(state); got != delay {
			t.Errorf("%s: %v, want %v", state, got, delay)
		}
	}
}

// Package controller keeps ManagedDatabase resources in step with the provisioning API.
package controller

import (
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"managed-database-operator/api/v1alpha1"
	"managed-database-operator/internal/provisioner"
)

const maxMessageBytes = 1024

type action int

const (
	actionCreate action = iota
	actionObserve
	actionDelete
	actionRelease
	actionNeedsHuman
)

func chooseAction(db *v1alpha1.ManagedDatabase) action {
	deleting := !db.DeletionTimestamp.IsZero()
	switch {
	case db.Status.DatabaseID != "" && deleting:
		return actionDelete
	case db.Status.DatabaseID != "":
		return actionObserve
	case db.Status.CreateAttemptedAt != nil:
		return actionNeedsHuman
	case deleting:
		return actionRelease
	}
	return actionCreate
}

func recheckAfter(state v1alpha1.State) time.Duration {
	if state == v1alpha1.StateProvisioning {
		return 5 * time.Second
	}
	return time.Minute
}

func externalName(db *v1alpha1.ManagedDatabase) string {
	return fmt.Sprintf("%s-%s-%s", db.Namespace, db.Name, db.UID)
}

// moved is the only way to change state: it replaces the old message and endpoint.
func moved(s v1alpha1.ManagedDatabaseStatus, state v1alpha1.State, message string) v1alpha1.ManagedDatabaseStatus {
	// API errors can be huge; ToValidUTF8 drops a rune cut in half.
	s.Message = strings.ToValidUTF8(message[:min(len(message), maxMessageBytes)], "")
	s.State, s.Endpoint = state, ""
	return s
}

func attemptStarted(s v1alpha1.ManagedDatabaseStatus, now metav1.Time) v1alpha1.ManagedDatabaseStatus {
	s.CreateAttemptedAt = &now
	return moved(s, v1alpha1.StateProvisioning, "")
}

func created(s v1alpha1.ManagedDatabaseStatus, id string) v1alpha1.ManagedDatabaseStatus {
	s.DatabaseID = id
	return moved(s, v1alpha1.StateProvisioning, "")
}

// notProcessed is only for a create that certainly made nothing: it allows another one.
func notProcessed(s v1alpha1.ManagedDatabaseStatus, err error) v1alpha1.ManagedDatabaseStatus {
	s.CreateAttemptedAt = nil
	return moved(s, v1alpha1.StateProvisioning, err.Error())
}

// needsHuman takes no error, so that repeating it changes nothing.
func needsHuman(db *v1alpha1.ManagedDatabase) v1alpha1.ManagedDatabaseStatus {
	return moved(db.Status, v1alpha1.StateUnknown, fmt.Sprintf(
		"The create outcome is unknown, so no other database will be created. "+
			"Search the provisioning API for the name %q. If the database exists, set status.databaseID to its ID; "+
			"if it does not, remove status.createAttemptedAt.", externalName(db)))
}

func observed(s v1alpha1.ManagedDatabaseStatus, found provisioner.Database) v1alpha1.ManagedDatabaseStatus {
	switch found.State {
	case provisioner.StateProvisioning:
		return moved(s, v1alpha1.StateProvisioning, "")
	case provisioner.StateReady:
		if found.Endpoint == "" {
			return moved(s, v1alpha1.StateUnknown, "The provisioning API reports READY without an endpoint.")
		}
		s = moved(s, v1alpha1.StateReady, "")
		s.Endpoint = found.Endpoint
		return s
	case provisioner.StateFailed:
		return moved(s, v1alpha1.StateFailed, "The database failed; a new one is not created automatically.")
	}
	return moved(s, v1alpha1.StateUnknown, fmt.Sprintf("The provisioning API reports an unsupported state %q.", found.State))
}

func gone(s v1alpha1.ManagedDatabaseStatus) v1alpha1.ManagedDatabaseStatus {
	return moved(s, v1alpha1.StateFailed,
		"The database no longer exists in the provisioning API; a new one is not created automatically.")
}

func deleteFailed(s v1alpha1.ManagedDatabaseStatus, err error) v1alpha1.ManagedDatabaseStatus {
	return moved(s, v1alpha1.StateDeleting, err.Error())
}

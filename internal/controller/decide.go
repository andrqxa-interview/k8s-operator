// Package controller keeps ManagedDatabase resources in step with the provisioning API.
package controller

import (
	"time"

	"managed-database-operator/api/v1alpha1"
)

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

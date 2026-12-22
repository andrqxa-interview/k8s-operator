// Package controller keeps ManagedDatabase resources in step with the provisioning API.
package controller

import "managed-database-operator/api/v1alpha1"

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

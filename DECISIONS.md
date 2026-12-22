# Decisions

## a. No duplicates, and the remaining risk

Before a `POST`, the operator writes `status.createAttemptedAt` with an optimistic lock. If the Kubernetes API does not accept that write, no `POST` is sent. With a marker but no `databaseID`, the operator never sends another `POST` itself: the resource becomes `Unknown`, with instructions in its message.

A 503, a 400 or a failed dial certainly created nothing, so the marker is removed and the create is retried with backoff.

Remaining risks:

- **Orphaned database.** It exists, but the operator does not have its ID: after a 500, a dropped connection, a timeout or any other unclear reply, or if the operator is killed (`kill -9`, a second Ctrl-C) before saving the ID, or if Kubernetes stays down while it retries the save (the ID is then only in the log). The external name `<namespace>-<name>-<uid>` lets a human find it.
- **False `Unknown`.** No database exists, but the operator cannot prove it. Any unclear outcome counts, even if nothing was processed (a wrong but reachable `-api-url` does this to every new resource), and so does any leftover marker, for example after a crash before the `POST`.

The API cannot say whether a database exists after a lost reply, so I chose "never two" over "always create"; both cannot be guaranteed.

This assumes 503 really means "not processed". A proxy returning 503 after forwarding the request would break the guarantee.

## b. What I would change in the API

An optional idempotency key on `POST`: a repeated key returns the existing database. The operator would send the resource UID and could retry any failure safely.

My case to the owning team: it is optional, so existing clients keep working; every client has this problem; and they would hunt for fewer lost databases. The fallback is lookup by name or client reference.

## c. Deletion that keeps failing

The finalizer stays, with no time limit. Giving up would leave an untracked database that somebody may pay for. Retries back off to one per minute; `STATE` shows `Deleting` and the message shows the error. An `Unknown` resource without a `databaseID` is held too, until a human resolves it.

Escape hatch: remove the finalizer by hand, accepting that the database may stay.

One assumption: the API's own 404 means "already deleted". So a similar but wrong API at `-api-url` would release resources whose databases still exist.

## d. Editing `sizeGB`

The API server rejects the edit, using a CEL rule on the whole `spec`. The user sees: "spec is immutable because the provisioning API cannot change a database; delete this resource (this destroys the data) and create a new one".

Unlike a drift condition, this tells the user at once and keeps `SIZE` truthful. The cost: fixing a typo means recreating, which destroys the data.

## e. Left out, and what next

- Conditions and Kubernetes events.
- RBAC and a container image.
- Leader election. The marker already stops a second instance from duplicating.
- Parallel workers: a hanging API delays the other resources.
- A staleness sign: during a long API outage, `status` keeps the last known value.
- An automated CRD test on a real API server.

Next: ask for the idempotency key, then alert on resources in `Unknown`.

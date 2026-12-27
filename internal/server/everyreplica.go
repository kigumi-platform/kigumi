package server

import (
	"maps"
	"net/http"
)

// Replicas of core that share a database are asked too when one of them
// reloads or restarts a plugin. The answer then has how each one did.

// The states of a ReplicaResult.
const (
	ReplicaDone     = "done"
	ReplicaFailed   = "failed"   // it could not do it, or a plugin it restarted is not ready
	ReplicaRejected = "rejected" // its kigumi.yml has a problem: it goes on with the last one
	ReplicaTimeout  = "timeout"  // it did not finish, or stopped: what it did is not known
	ReplicaSkipped  = "skipped"  // it was not asked
)

// ReplicaStates are all of them.
var ReplicaStates = []string{ReplicaDone, ReplicaFailed, ReplicaRejected, ReplicaTimeout, ReplicaSkipped}

// ReplicaResult is how one replica of core did.
type ReplicaResult struct {
	Name string `json:"name"`
	// Self is the replica that answers.
	Self  bool   `json:"self,omitempty"`
	State string `json:"state"`
	// Message is why it is not done.
	Message string `json:"message,omitempty"`
	// Problems are those of its kigumi.yml.
	Problems []string `json:"problems,omitempty"`
	*Changes          // of a reload
}

// EveryReplica is how each replica of core did, empty when there is one without a
// database.
type EveryReplica struct {
	Replicas []ReplicaResult `json:"replicas,omitempty"`
	// ReplicasError is why the other replicas could not be asked.
	ReplicasError string `json:"replicasError,omitempty"`
	// Command ties the audit events of all replicas together.
	Command string `json:"-"`
}

// auditData is what the audit event says of the other replicas.
func (e EveryReplica) auditData() map[string]any {
	var not []string
	for _, c := range e.Replicas {
		if c.State != ReplicaDone {
			not = append(not, c.Name)
		}
	}
	data := map[string]any{}
	if len(not) > 0 {
		data["notDone"] = not
	}
	if e.ReplicasError != "" {
		data["othersAsked"] = false
	}
	return data
}

// noteEveryReplica adds e, and more, to the request's audit event.
func noteEveryReplica(r *http.Request, e EveryReplica, more map[string]any) {
	data := e.auditData()
	maps.Copy(data, more)
	noteAuditActor(r, nil, data)
	if a := access(r.Context()); a != nil && a.audit != nil {
		a.audit.correlation = e.Command
	}
}

// BusyError is a reload or restart that has to wait for another.
type BusyError struct{ Message string }

func (e *BusyError) Error() string { return e.Message }

// NoChanges is a reload that changed nothing.
func NoChanges() Changes {
	return Changes{Added: []string{}, Removed: []string{}, Restarted: []string{}, Updated: []string{}, NeedsRestart: []string{}, Warnings: []string{}}
}

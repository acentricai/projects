package api

import "github.com/acentricai/projects/core/internal/id"

// The stream starts with one event named "start", whose data is a ChangesStart.
// Every following event is a Change. After a lost connection, send the last
// number as Last-Event-ID, which browsers do by themselves, or as ?after=.
var changesRoutes = []Route{
	{Method: "GET", Path: "/v1/changes", For: Browser, Events: Change{}},
}

// ChangeHeader carries the number of the latest change at the moment that a list for
// a screen was read, taken in the same transaction. A client that opens the stream
// after that number misses nothing. Every route with such a list sends it.
const ChangeHeader = "Projects-Change"

// ChangesStart is the number from which the stream continues. If it is not the
// number the client asked for, the client must read everything on screen again.
type ChangesStart struct {
	Number int64 `json:"number"`
}

// Change says that an object is new, different or gone. The client reads the
// object to find out which. Numbers only grow. If an object changes several
// times, a client that was away gets only the last change.
//
// What is not stored, such as the phase of a member, changes without a new number: the
// last one is repeated. A client that was away does not get these changes later.
type Change struct {
	Number  int64      `json:"number"`
	Kind    ObjectKind `json:"kind"`
	ID      string     `json:"id"`
	Project id.Project `json:"project,omitempty"` // Set for member changes.
}

// ObjectKind is the kind of an object that screens show.
type ObjectKind string

const (
	ObjectAccount ObjectKind = "account"
	ObjectGitHub  ObjectKind = "github" // There is one, with the ID "settings".
	ObjectMachine ObjectKind = "machine"
	ObjectMember  ObjectKind = "member"
	ObjectOwner   ObjectKind = "owner" // There is one, with the ID "owner".
	ObjectProject ObjectKind = "project"
)

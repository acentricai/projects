package provider

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Authenticator operates before opening the provider. A pending challenge
// holds the exclusive profile lease until completion, cancellation or expiry.
type Authenticator interface {
	Status(context.Context) (Account, error)
	StartSignIn(context.Context) (SignIn, error)
	CompleteSignIn(context.Context, string, SignInInput) (Account, error)
	CancelSignIn(context.Context, string) error
	SignOut(context.Context) error
	Close() error
}

var (
	ErrNotSignedIn       = fmt.Errorf("signed out: %w", ErrLogin)
	ErrAlreadySignedIn   = errors.New("profile already signed in")
	ErrSignInExpired     = errors.New("sign-in expired or unknown")
	ErrSignInInput       = errors.New("invalid sign-in input")
	ErrSignInBusy        = errors.New("sign-in completion in progress")
	ErrLimitsUnavailable = errors.New("subscription limits lookup failed")
	ErrAuth              = errors.New("native authentication failed")
)

type Account struct {
	ID                     string // Application account label, never a credential or native user ID.
	Provider               string
	Email, Plan, Workspace string // Empty when unavailable.
}

type SignInFlow string

const (
	SignInBrowser    SignInFlow = "browser"
	SignInCode       SignInFlow = "code"        // Collect a code from the user.
	SignInDeviceCode SignInFlow = "device_code" // Display UserCode for the user to enter on the provider site.
)

// SignIn is private to the initiating user. Do not log it or the input.
type SignIn struct {
	ID        string
	Flow      SignInFlow
	URL       string
	UserCode  string `json:",omitempty"` // Only populated for SignInDeviceCode. Never pass it to CompleteSignIn.
	ExpiresAt time.Time
}

type SignInInput struct{ Code string }

type Catalog []Model

func (c Catalog) Find(id string) (Model, bool) {
	for _, m := range c {
		if m.ID == id {
			return m, true
		}
	}
	return Model{}, false
}

type Model struct {
	Provider          string
	ID                string // Native selection, possibly an alias.
	ResolvedID        string // If advertised, prefer this to pin a session.
	Name, Description string
	IsDefault         bool
	Capabilities      ModelCapabilities
}

// Nil flags and slices mean unknown. An explicit empty slice means no
// choices. Defaults are reported by the provider, not current session values.
type ModelCapabilities struct {
	Reasoning  ReasoningCapabilities
	Persistent PersistentCapabilities
	Output     OutputCapabilities
}

type ReasoningCapabilities struct {
	Supported *bool
	Levels    []Reasoning
	Default   Reasoning
}

type PersistentCapabilities struct{ Supported *bool }

type OutputCapabilities struct {
	SupportsVerbosity *bool
	DefaultVerbosity  Verbosity
}

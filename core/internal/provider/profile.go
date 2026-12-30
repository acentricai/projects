package provider

import "path/filepath"

// Profile binds an account to a private directory that holds its native login.
// Every account has its own directory.
type Profile struct {
	AccountID string
	Home      string
}

func (p Profile) Validate() error {
	if p.AccountID == "" || !filepath.IsAbs(p.Home) {
		return ErrInvalidRequest
	}
	return nil
}

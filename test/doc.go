// Package test runs the real programs together. The tests run only when the
// environment says so, because Go cannot see that a program they build has
// changed: make check runs TestSmoke, and make system runs all of them.
package test

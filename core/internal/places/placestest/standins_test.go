package placestest

import "testing"

func TestStandIns(t *testing.T) {
	t.Run("computer", func(t *testing.T) { Run(t, func(*testing.T) Setup { return NewComputer().Setup() }) })
	t.Run("sandboxes", func(t *testing.T) { Run(t, func(*testing.T) Setup { return NewSandboxes().Setup() }) })
}

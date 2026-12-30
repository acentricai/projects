package api

import "slices"

// Routes is every route of Core. Add one line per module.
var Routes = slices.Concat(
	statusRoutes,
	changesRoutes,
	clientRoutes,
	hostRoutes,
	machineRoutes,
	CommandRoutes,
	ownerRoutes,
	projectRoutes,
)

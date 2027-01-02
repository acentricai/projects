package api

import "slices"

// Routes is every route of Core. Add one line per module.
var Routes = slices.Concat(
	boatRoutes,
	statusRoutes,
	changesRoutes,
	attachmentRoutes,
	clientRoutes,
	githubRoutes,
	hostRoutes,
	machineRoutes,
	CommandRoutes,
	memberRoutes,
	messageRoutes,
	accountRoutes,
	ownerRoutes,
	pairingRoutes,
	placeRoutes,
	previewRoutes,
	projectRoutes,
	resourceRoutes,
	transcriptRoutes,
	terminalRoutes,
	workspaceRoutes,
	setupRoutes,
	templateRoutes,
)

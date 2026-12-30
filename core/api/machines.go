package api

import "github.com/acentricai/projects/core/internal/id"

var machineRoutes = []Route{
	{Method: "POST", Path: "/v1/machines", For: Operator, Key: true, Request: AttachMachine{}, Response: AttachedMachine{}},
}

// AttachMachine binds a Machine to an already enrolled Host.
type AttachMachine struct {
	Host id.Host `json:"host_id"`
}

type AttachedMachine struct {
	ID id.Machine `json:"id"`
}

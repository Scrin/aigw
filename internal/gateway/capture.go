package gateway

import "github.com/Scrin/aigw/internal/api"

// recordContent records the call's content on its span and events, as its capture mode says. (M2)
func (c *call) recordContent(api.Observation) {}

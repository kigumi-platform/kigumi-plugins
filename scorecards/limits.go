package main

import "regexp"

// The limits of the kinds, as their schemas state them.
const (
	maxKinds      = 20
	maxExpression = 2000
	maxMessage    = 300
	maxChecks     = 50
	maxGoals      = 20
	maxTitle      = 80
	maxReason     = 500
	maxWeight     = 100
	defMinKnown   = 80
)

var (
	kindRefRE = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)
	idRE      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)
)

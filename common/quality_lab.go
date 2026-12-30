package common

// QualityLab is set only by the explicit, loopback-only quality-lab entry
// point, before starting workers. A gateway never enables this by env.
var QualityLab bool

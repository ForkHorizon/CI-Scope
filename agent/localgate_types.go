// Wire types for local gate jobs and reports.
package agent

// LocalGateJob is one pull request the server wants checked on this device.
type LocalGateJob struct {
	ID         string `json:"id"`
	Repository string `json:"repository"`
	// HeadRepository is where the pull request's branch lives; the server only queues ones equal to Repository.
	HeadRepository string `json:"headRepository,omitempty"`
	PullRequest    int    `json:"pullRequest"`
	HeadSHA        string `json:"headSha"`
	BaseSHA        string `json:"baseSha"`
	HeadBranch     string `json:"headBranch"`
	BaseBranch     string `json:"baseBranch"`
	// ConfigVersion is the project config version fixed when the pull request was queued; zero when not set.
	ConfigVersion int `json:"configVersion,omitempty"`
}

// LocalGateCheck is the outcome of a single check inside a report.
type LocalGateCheck struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Required bool   `json:"required"`
	Detail   string `json:"detail"`
}

// LocalGateReport is what the server turns into the GitHub check run.
type LocalGateReport struct {
	Status      string           `json:"status"`
	Summary     string           `json:"summary"`
	Checks      []LocalGateCheck `json:"checks"`
	CompletedAt int64            `json:"completedAt"`
	// ConfigVersion is the server config version the run used; zero when unknown.
	ConfigVersion int `json:"configVersion,omitempty"`
	// Environment marks a failure of the agent's machine, not of the pull request: the code was never checked.
	Environment bool `json:"environment,omitempty"`
	// Thermal is the most heat of this machine during the run; nil when it could not be read.
	Thermal *LocalGateThermal `json:"thermal,omitempty"`
}

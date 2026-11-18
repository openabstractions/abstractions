package main

type agentHelperUpdateResult struct {
	Outcome         string `json:"outcome"`
	Enrollment      string `json:"enrollment"`
	Backup          string `json:"backup,omitempty"`
	RestartRequired bool   `json:"restart_required,omitempty"`
	Intent          string `json:"intent,omitempty"`
	Question        string `json:"question,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

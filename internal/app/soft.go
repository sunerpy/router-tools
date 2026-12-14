package app

// SoftResult distinguishes installation verification from reboot verification.
type SoftResult struct {
	Outcome        string   `json:"outcome"`
	Verified       bool     `json:"verified"`
	RebootVerified bool     `json:"reboot_verified"`
	Warnings       []string `json:"warnings,omitempty"`
	// HostKeySaved: the router's SSH host key, checked against the key the connection verified, is saved so
	// that soft persistence restores it at boot. Telnet runs never save it.
	HostKeySaved bool `json:"host_key_saved"`
	// WriteStarted is set before the adapter issues its first device write; it is the only evidence
	// that may mark a failed run as having changed nothing on the router.
	WriteStarted bool `json:"write_started"`
}

// RebootResult records one verified boot transition and final SSH/soft evidence.
type RebootResult struct {
	OldBootID    string `json:"old_boot_id"`
	NewBootID    string `json:"new_boot_id"`
	SSHVerified  bool   `json:"ssh_verified"`
	SoftVerified bool   `json:"soft_verified"`
	// WriteStarted is set before the reboot command is sent and stays set for every later failure.
	WriteStarted bool `json:"write_started"`
}

package service

// SetChannelSchedulerSoftExit changes only admission mode. It shares the
// quarantine/policy lock so a concurrent isolation cannot be undone by resume.
func SetChannelSchedulerSoftExit(id int, enabled bool) (uint64, error) {
	quarantineConfigPolicyMu.Lock()
	defer quarantineConfigPolicyMu.Unlock()
	if err := RefreshChannelScheduler(); err != nil {
		return 0, err
	}
	return channelSchedulerEngine.SetSoftExit(id, enabled)
}

// SetChannelSchedulerFailureSoftExit never lets a queued failure action cross
// an explicit restoration or credential replacement.
func SetChannelSchedulerFailureSoftExit(id int, identity string, epoch uint64) (uint64, error) {
	quarantineConfigPolicyMu.Lock()
	defer quarantineConfigPolicyMu.Unlock()
	if err := RefreshChannelScheduler(); err != nil {
		return 0, err
	}
	return channelSchedulerEngine.SetSoftExitForAdmission(id, identity, epoch)
}

// RestoreChannelSchedulerAdmission serializes the explicit override with
// quarantine and refreshes authoritative status before clearing admission.
func RestoreChannelSchedulerAdmission(id int) (uint64, error) {
	quarantineConfigPolicyMu.Lock()
	defer quarantineConfigPolicyMu.Unlock()
	if err := RefreshChannelScheduler(); err != nil {
		return 0, err
	}
	return channelSchedulerEngine.RestoreAdmission(id)
}

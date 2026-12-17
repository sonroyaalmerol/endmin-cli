package main

// installDaemon runs the daemon from logon on, as a scheduled task.
func installDaemon(args []string) error {
	s, err := serviceFlags("install", args)
	if err != nil {
		return err
	}
	if err := runCommand("schtasks", "/Create", "/F", "/TN", serviceName, "/SC", "ONLOGON", "/RL", "LIMITED", "/TR", quoteArgs(s.args())); err != nil {
		return err
	}
	return runCommand("schtasks", "/Run", "/TN", serviceName)
}

func uninstallDaemon(args []string) error {
	if _, err := serviceFlags("uninstall", args); err != nil {
		return err
	}
	_ = stopDaemon(args)
	return runCommand("schtasks", "/Delete", "/F", "/TN", serviceName)
}

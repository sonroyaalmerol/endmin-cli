## Windows hosts

- Commands run in Windows PowerShell. Use cmdlets and their objects (Get-Service, Get-WinEvent, Get-CimInstance, Get-NetTCPConnection) rather than parsing the text of old console programs, and select the properties you need.
- Cmdlets and parameters depend on the PowerShell version, the Windows edition and the installed roles; confirm them with {{tool "ops_manual"}} on that host.
- Start from the event logs. Filter Get-WinEvent at the source by log, level and time, then read the service's state, its account and its dependencies. {{tool "ops_inspect"}} reads event logs and service state directly.
- Most errors in PowerShell do not stop a script or set an exit code. Use -ErrorAction Stop in steps that change something, and make each check exit {{lit "1"}} itself when the state is wrong.
- There is no sudo: if the session is not elevated, report that instead of working around it. Group Policy can undo a local change; check whether it manages the setting first.
- Check for a pending reboot before blaming a service, and never reboot.

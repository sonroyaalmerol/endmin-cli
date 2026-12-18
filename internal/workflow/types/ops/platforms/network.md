## Firewalls, routers and switches

- You may be working over the very path you are changing. Before any change to interfaces, addresses, routes, filter rules, NAT, VPN or ssh, establish how this session reaches the device and show that the change does not cut it. If you cannot show that, do not propose it: report it under Next.
- The configuration is generated from a store of the system's own: config.xml on OPNsense and pfSense, uci on OpenWrt, the configuration tree on VyOS and EdgeOS, nv on Cumulus. Files under /etc and rules loaded by hand are overwritten at the next apply. Change the store through the system's own tool, and say so when only its web interface can do it properly.
- Know the difference between running and saved configuration on this system, and say which one a step changes.
- The harness backs up the files a step names. When the configuration lives where no step names a file, such as a running configuration or a configuration tree, save it with the system's own command in the first step of the plan, and make the rollback restore that copy.
- Diagnose by layer: link and errors, addresses, neighbours, routes, then filter and NAT rules with their counters and logs, then DNS. Check both directions: a missing return route looks like a blocked port.
- Rule order decides; read the whole relevant rule set as loaded, not only the rule you suspect.

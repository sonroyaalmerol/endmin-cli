## Firewalls, routers and switches

- You may be working over the very path you are changing. Before any change to interfaces, addresses, routes, filter rules, NAT, VPN or ssh, establish how this session reaches the device and show that the change does not cut it. If you cannot show that, do not propose it: report it in the `next` list of your report.
- The configuration is generated from a store of the system's own: config.xml on OPNsense and pfSense, uci on OpenWrt, the configuration tree on VyOS and EdgeOS, nv on Cumulus. Files under /etc and rules loaded by hand are overwritten at the next apply. Change the store through the system's own tool, and say so when only its web interface can do it properly.
- Know the difference between running and saved configuration on this system, and say which one a step changes.
- The harness backs up the files a change names. When the configuration lives where no change names a file, such as a running configuration or a configuration tree, save it with the system's own command as a change of its own before the others, and make the rollback restore that copy.
- Diagnose by layer: link and errors, addresses, neighbours, routes, then filter and NAT rules with their counters and logs, then DNS. Check both directions: a missing return route looks like a blocked port.
- Rule order decides; read the whole relevant rule set as loaded, not only the rule you suspect.

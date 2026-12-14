package firewall

import (
	"fmt"
	"strconv"
	"strings"
)

func buildCommunicationRules(rules []FirewallRule) error {
	for _, r := range rules {
		chain, err := normalizeFirewallChain(r.Chain)
		if err != nil {
			return err
		}
		target, err := normalizeFirewallAction(r.Action)
		if err != nil {
			return err
		}

		protos, err := normalizeProtocolList(r.Protocols)
		if err != nil {
			return err
		}

		for _, proto := range protos {
			args := []string{"-A", chain}
			if r.SourceIP != "" {
				args = append(args, "-s", r.SourceIP)
			}
			if r.DestinationIP != "" {
				args = append(args, "-d", r.DestinationIP)
			}
			if proto != "" {
				args = append(args, "-p", proto)
			}
			if r.SourcePort != nil && protoSupportsPorts(proto) {
				args = append(args, "--sport", strconv.Itoa(*r.SourcePort))
			}
			if r.DestinationPort != nil && protoSupportsPorts(proto) {
				args = append(args, "--dport", strconv.Itoa(*r.DestinationPort))
			}
			if strings.TrimSpace(r.Comment) != "" {
				args = append(args, "-m", "comment", "--comment", r.Comment)
			}
			args = append(args, "-j", target)
			if err := iptables("filter", args...); err != nil {
				return err
			}
		}
	}
	return nil
}
func buildPortForwardRules(rules []FirewallPortRule, manageNat bool) error {
	if !manageNat {
		return nil
	}

	if err := clearManagedNatOutputRules(); err != nil {
		return err
	}

	localRedirects := make([]FirewallPortRule, 0)
	preroutingRedirects := make([]FirewallPortRule, 0)
	dnatForwards := make([]FirewallPortRule, 0)
	for _, r := range rules {
		if !isManagedPortForward(r) {
			continue
		}
		chain := strings.ToLower(strings.TrimSpace(r.Chain))
		if chain == "" {
			if isLocalRedirectDestination(r.DestinationIP) {
				chain = "output"
			} else {
				chain = "prerouting"
			}
		}
		if chain == "output" {
			localRedirects = append(localRedirects, r)
		} else if chain == "prerouting_redirect" {
			preroutingRedirects = append(preroutingRedirects, r)
		} else {
			dnatForwards = append(dnatForwards, r)
		}
	}

	if err := buildNatOutputRedirectRules(localRedirects); err != nil {
		return err
	}
	if err := buildNatPreroutingRedirectRules(preroutingRedirects); err != nil {
		return err
	}

	if len(dnatForwards) == 0 {
		return nil
	}

	if err := sysctlWrite("net.ipv4.ip_forward", "1"); err != nil {
		logger.Warn().Err(err).Msg("failed to enable ip_forward")
	}

	if err := iptables("nat", "-A", firewallChainNatPostrouting, "-m", "conntrack", "--ctstate", "DNAT", "-j", "MASQUERADE"); err != nil {
		return err
	}

	for _, r := range dnatForwards {
		protos, err := normalizeProtocolList(r.Protocols)
		if err != nil {
			return err
		}

		for _, proto := range protos {
			if proto == "" {
				continue
			}

			preroutingArgs := []string{
				"-A", firewallChainNatPrerouting,
				"-p", proto,
				"--dport", strconv.Itoa(r.SourcePort),
			}
			if strings.TrimSpace(r.Comment) != "" {
				preroutingArgs = append(preroutingArgs, "-m", "comment", "--comment", r.Comment)
			}
			preroutingArgs = append(
				preroutingArgs,
				"-j", "DNAT",
				"--to-destination", fmt.Sprintf("%s:%d", r.DestinationIP, r.DestinationPort),
			)
			if err := iptables("nat", preroutingArgs...); err != nil {
				return err
			}

			forwardArgs := []string{
				"-A", firewallChainForward,
				"-p", proto,
				"-d", r.DestinationIP,
				"--dport", strconv.Itoa(r.DestinationPort),
				"-m", "conntrack",
				"--ctstate", "NEW,ESTABLISHED,RELATED",
			}
			if strings.TrimSpace(r.Comment) != "" {
				forwardArgs = append(forwardArgs, "-m", "comment", "--comment", r.Comment)
			}
			forwardArgs = append(forwardArgs, "-j", "ACCEPT")
			if err := iptables("filter", forwardArgs...); err != nil {
				return err
			}
		}
	}

	return nil
}
func buildNatPreroutingRedirectRules(rules []FirewallPortRule) error {
	for _, r := range rules {
		protos, err := normalizeProtocolList(r.Protocols)
		if err != nil {
			return err
		}
		for _, proto := range protos {
			if proto == "" {
				continue
			}
			args := []string{
				"-A", firewallChainNatPrerouting,
				"-p", proto,
				"--dport", strconv.Itoa(r.SourcePort),
			}
			if strings.TrimSpace(r.Comment) != "" {
				args = append(args, "-m", "comment", "--comment", r.Comment)
			}
			args = append(
				args,
				"-j", "REDIRECT",
				"--to-ports", strconv.Itoa(r.DestinationPort),
			)
			if err := iptables("nat", args...); err != nil {
				return err
			}
		}
	}
	return nil
}
func isLocalRedirectDestination(dstIP string) bool {
	switch strings.TrimSpace(dstIP) {
	case "0.0.0.0", "127.0.0.1":
		return true
	default:
		return false
	}
}
func clearManagedNatOutputRules() error {
	out, err := iptablesOutput("nat", "-S", "OUTPUT")
	if err != nil {
		if isIptablesTableMissingErr(err) {
			return nil
		}
		return err
	}

	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "-A OUTPUT ") {
			continue
		}
		if !strings.Contains(line, "--comment") {
			continue
		}
		if !strings.Contains(line, firewallNatOutputCommentPrefix) {
			continue
		}
		tokens, err := splitShellLike(line)
		if err != nil || len(tokens) < 2 {
			continue
		}
		if tokens[0] != "-A" || tokens[1] != "OUTPUT" {
			continue
		}
		tokens[0] = "-D"
		_ = iptables("nat", tokens...)
	}
	return nil
}
func buildNatOutputRedirectRules(rules []FirewallPortRule) error {
	for _, r := range rules {
		protos, err := normalizeProtocolList(r.Protocols)
		if err != nil {
			return err
		}
		comment := formatManagedPortForwardComment(r.Comment)
		for _, proto := range protos {
			if proto == "" {
				continue
			}
			args := []string{
				"-A", "OUTPUT",
				"-p", proto,
				"--dport", strconv.Itoa(r.SourcePort),
				"-m", "comment", "--comment", comment,
				"-j", "REDIRECT",
				"--to-ports", strconv.Itoa(r.DestinationPort),
			}
			if err := iptables("nat", args...); err != nil {
				return err
			}
		}
	}
	return nil
}
func formatManagedPortForwardComment(userComment string) string {
	c := strings.TrimSpace(userComment)
	if c == "" {
		return firewallNatOutputCommentPrefix
	}
	return firewallNatOutputCommentPrefix + ":" + c
}
func normalizeFirewallChain(chain string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(chain)) {
	case "input":
		return firewallChainInput, nil
	case "output":
		return firewallChainOutput, nil
	case "forward":
		return firewallChainForward, nil
	default:
		return "", fmt.Errorf("unsupported chain %q", chain)
	}
}
func normalizeFirewallAction(action string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "accept":
		return "ACCEPT", nil
	case "drop":
		return "DROP", nil
	case "reject":
		return "REJECT", nil
	case "disabled":
		return "disabled", nil
	default:
		return "", fmt.Errorf("unsupported action %q", action)
	}
}
func normalizeFirewallProtocol(proto string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "any":
		return "", nil
	case "tcp", "udp", "icmp", "igmp", "sctp", "dccp":
		return strings.ToLower(strings.TrimSpace(proto)), nil
	default:
		return "", fmt.Errorf("unsupported protocol %q", proto)
	}
}
func normalizeProtocolList(protos []string) ([]string, error) {
	hasAny := false
	normalized := make([]string, 0, len(protos))
	for _, p := range protos {
		np, err := normalizeFirewallProtocol(p)
		if err != nil {
			return nil, err
		}
		if np == "" {
			hasAny = true
			continue
		}
		normalized = append(normalized, np)
	}
	if hasAny {
		return []string{""}, nil
	}
	if len(normalized) == 0 {
		return []string{""}, nil
	}
	return normalized, nil
}
func protoSupportsPorts(proto string) bool {
	switch proto {
	case "tcp", "udp", "sctp", "dccp":
		return true
	default:
		return false
	}
}

package firewall

import (
	"fmt"
	"net"
	"os/exec"
	"strings"
)

func ApplyFirewallConfig(cfg *FirewallConfig) error {
	if cfg == nil {
		return nil
	}

	if _, err := exec.LookPath("iptables"); err != nil {
		return fmt.Errorf("iptables not found: %w", err)
	}

	if err := validateFirewallConfig(cfg); err != nil {
		return err
	}

	needPortForward := len(cfg.PortForwards) > 0
	natSupported, err := iptablesTableSupported("nat")
	if err != nil {
		return err
	}
	if needPortForward && !natSupported {
		return fmt.Errorf("iptables nat table not supported; port forwarding unavailable")
	}

	manageNat := natSupported

	if err := ensureFirewallChains(manageNat); err != nil {
		return err
	}

	if err := flushFirewallChains(manageNat); err != nil {
		return err
	}

	if err := ensureFirewallJumps(manageNat); err != nil {
		return err
	}

	if err := buildBaseRules(cfg.Base); err != nil {
		return err
	}

	if err := buildCommunicationRules(cfg.Rules); err != nil {
		return err
	}

	if err := buildPortForwardRules(cfg.PortForwards, manageNat); err != nil {
		return err
	}

	if err := appendDefaultPolicies(cfg.Base); err != nil {
		return err
	}

	return nil
}
func validateFirewallConfig(cfg *FirewallConfig) error {
	policies := []struct {
		name  string
		value string
	}{
		{"inputPolicy", cfg.Base.InputPolicy},
		{"outputPolicy", cfg.Base.OutputPolicy},
		{"forwardPolicy", cfg.Base.ForwardPolicy},
	}
	for _, p := range policies {
		if _, err := normalizeFirewallAction(p.value); err != nil {
			return fmt.Errorf("invalid %s: %w", p.name, err)
		}
	}

	for i, r := range cfg.Rules {
		if _, err := normalizeFirewallChain(r.Chain); err != nil {
			return fmt.Errorf("rules[%d].chain: %w", i, err)
		}
		if r.SourceIP != "" && !isValidIPOrCIDR(r.SourceIP) {
			return fmt.Errorf("rules[%d].sourceIP: invalid ip", i)
		}
		if r.DestinationIP != "" && !isValidIPOrCIDR(r.DestinationIP) {
			return fmt.Errorf("rules[%d].destinationIP: invalid ip", i)
		}
		if r.SourcePort != nil && (*r.SourcePort < 1 || *r.SourcePort > 65535) {
			return fmt.Errorf("rules[%d].sourcePort: out of range", i)
		}
		if r.DestinationPort != nil && (*r.DestinationPort < 1 || *r.DestinationPort > 65535) {
			return fmt.Errorf("rules[%d].destinationPort: out of range", i)
		}
		if len(r.Protocols) == 0 {
			return fmt.Errorf("rules[%d].protocols: required", i)
		}
		for _, proto := range r.Protocols {
			if _, err := normalizeFirewallProtocol(proto); err != nil {
				return fmt.Errorf("rules[%d].protocols: %w", i, err)
			}
		}
		if _, err := normalizeFirewallAction(r.Action); err != nil {
			return fmt.Errorf("rules[%d].action: %w", i, err)
		}
	}

	for i, r := range cfg.PortForwards {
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
		if chain != "output" && chain != "prerouting" && chain != "prerouting_redirect" {
			return fmt.Errorf("portForwards[%d].chain: unsupported", i)
		}
		if r.SourcePort < 1 || r.SourcePort > 65535 {
			return fmt.Errorf("portForwards[%d].sourcePort: out of range", i)
		}
		if r.DestinationPort < 1 || r.DestinationPort > 65535 {
			return fmt.Errorf("portForwards[%d].destinationPort: out of range", i)
		}
		if chain == "prerouting" {
			ip := net.ParseIP(r.DestinationIP)
			if ip == nil {
				return fmt.Errorf("portForwards[%d].destinationIP: invalid ip", i)
			}
			if ip.IsUnspecified() {
				return fmt.Errorf("portForwards[%d].destinationIP: invalid ip", i)
			}
		}
		if chain != "prerouting" && r.DestinationIP != "" && net.ParseIP(r.DestinationIP) == nil {
			return fmt.Errorf("portForwards[%d].destinationIP: invalid ip", i)
		}
		if len(r.Protocols) == 0 {
			return fmt.Errorf("portForwards[%d].protocols: required", i)
		}
		for _, proto := range r.Protocols {
			if _, err := normalizeFirewallProtocol(proto); err != nil {
				return fmt.Errorf("portForwards[%d].protocols: %w", i, err)
			}
			switch strings.ToLower(strings.TrimSpace(proto)) {
			case "tcp", "udp", "sctp", "dccp":
			default:
				return fmt.Errorf("portForwards[%d].protocols: %s not supported for port forwarding", i, proto)
			}
		}
	}

	return nil
}
func isManagedPortForward(r FirewallPortRule) bool {
	return r.Managed == nil || *r.Managed
}
func isValidIPOrCIDR(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" {
		return false
	}
	if strings.Contains(t, "/") {
		_, _, err := net.ParseCIDR(t)
		return err == nil
	}
	return net.ParseIP(t) != nil
}
func ensureFirewallChains(needNat bool) error {
	for _, chain := range []string{firewallChainInput, firewallChainOutput, firewallChainForward} {
		if err := ensureChain("filter", chain); err != nil {
			return err
		}
	}
	if needNat {
		for _, chain := range []string{firewallChainNatPrerouting, firewallChainNatPostrouting} {
			if err := ensureChain("nat", chain); err != nil {
				return err
			}
		}
	}
	return nil
}
func flushFirewallChains(needNat bool) error {
	for _, chain := range []string{firewallChainInput, firewallChainOutput, firewallChainForward} {
		if err := iptables("filter", "-F", chain); err != nil {
			return err
		}
	}
	if needNat {
		for _, chain := range []string{firewallChainNatPrerouting, firewallChainNatPostrouting} {
			if err := iptables("nat", "-F", chain); err != nil {
				return err
			}
		}
	}
	return nil
}
func ensureFirewallJumps(needNat bool) error {
	if err := ensureJump("filter", "INPUT", firewallChainInput); err != nil {
		return err
	}
	if err := ensureJump("filter", "OUTPUT", firewallChainOutput); err != nil {
		return err
	}
	if err := ensureJump("filter", "FORWARD", firewallChainForward); err != nil {
		return err
	}
	if needNat {
		if err := ensureJump("nat", "PREROUTING", firewallChainNatPrerouting); err != nil {
			return err
		}
		if err := ensureJump("nat", "POSTROUTING", firewallChainNatPostrouting); err != nil {
			return err
		}
	}
	return nil
}
func iptablesTableSupported(table string) (bool, error) {
	err := iptables(table, "-S")
	if err == nil {
		return true, nil
	}
	if isIptablesTableMissingErr(err) {
		return false, nil
	}
	return false, err
}
func isIptablesTableMissingErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	if strings.Contains(msg, "Table does not exist") {
		return true
	}
	if strings.Contains(msg, "can't initialize iptables table") {
		return true
	}
	return false
}
func buildBaseRules(base FirewallBaseRule) error {
	if err := iptables("filter", "-A", firewallChainInput, "-i", "lo", "-j", "ACCEPT"); err != nil {
		return err
	}
	if err := iptables("filter", "-A", firewallChainOutput, "-o", "lo", "-j", "ACCEPT"); err != nil {
		return err
	}

	for _, chain := range []string{firewallChainInput, firewallChainOutput, firewallChainForward} {
		if err := iptables("filter", "-A", chain, "-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED", "-j", "ACCEPT"); err != nil {
			return err
		}
	}

	return nil
}
func appendDefaultPolicies(base FirewallBaseRule) error {

	inputDefault, err := normalizeFirewallAction(base.InputPolicy)
	if err != nil {
		return err
	}
	outputDefault, err := normalizeFirewallAction(base.OutputPolicy)
	if err != nil {
		return err
	}
	forwardDefault, err := normalizeFirewallAction(base.ForwardPolicy)
	if err != nil {
		return err
	}

	if inputDefault != "disabled" {
		if err := iptables("filter", "-A", firewallChainInput, "-j", inputDefault, "-m", "comment", "--comment", "picokvm-firewall-default-policy"); err != nil {
			return err
		}
	} else {
	}
	if outputDefault != "disabled" {
		if err := iptables("filter", "-A", firewallChainOutput, "-j", outputDefault, "-m", "comment", "--comment", "picokvm-firewall-default-policy"); err != nil {
			return err
		}
	} else {
	}
	if forwardDefault != "disabled" {
		if err := iptables("filter", "-A", firewallChainForward, "-j", forwardDefault, "-m", "comment", "--comment", "picokvm-firewall-default-policy"); err != nil {
			return err
		}
	} else {
	}

	return nil
}

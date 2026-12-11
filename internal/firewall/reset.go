package firewall

import (
	"errors"
	"os/exec"
	"strings"
)

func ResetForFactory() {
	if _, err := exec.LookPath("iptables"); err != nil {
		return
	}

	_ = removeFirewallJumps(false)
	_ = removeFirewallChains(false)

	natSupported, err := iptablesTableSupported("nat")
	if err == nil && natSupported {
		_ = removeFirewallJumps(true)
		_ = removeFirewallChains(true)
	}

	_ = sysctlWrite("net.ipv4.ip_forward", "0")
}
func removeFirewallJumps(needNat bool) error {
	if err := removeJumpAll("filter", "INPUT", firewallChainInput); err != nil {
		return err
	}
	if err := removeJumpAll("filter", "OUTPUT", firewallChainOutput); err != nil {
		return err
	}
	if err := removeJumpAll("filter", "FORWARD", firewallChainForward); err != nil {
		return err
	}
	if needNat {
		if err := removeJumpAll("nat", "PREROUTING", firewallChainNatPrerouting); err != nil {
			return err
		}
		if err := removeJumpAll("nat", "POSTROUTING", firewallChainNatPostrouting); err != nil {
			return err
		}
	}
	return nil
}
func removeJumpAll(table, fromChain, toChain string) error {
	for i := 0; i < 16; i++ {
		err := iptables(table, "-D", fromChain, "-j", toChain)
		if err == nil {
			continue
		}
		if isNoSuchRuleErr(err) {
			return nil
		}
		return err
	}
	return nil
}
func removeFirewallChains(needNat bool) error {
	for _, chain := range []string{firewallChainInput, firewallChainOutput, firewallChainForward} {
		_ = iptables("filter", "-F", chain)
		_ = iptables("filter", "-X", chain)
	}
	if needNat {
		for _, chain := range []string{firewallChainNatPrerouting, firewallChainNatPostrouting} {
			_ = iptables("nat", "-F", chain)
			_ = iptables("nat", "-X", chain)
		}
	}
	return nil
}
func isNoSuchRuleErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	if strings.Contains(msg, "No chain/target/match by that name") {
		return true
	}
	if strings.Contains(msg, "Bad rule") {
		return true
	}
	if strings.Contains(msg, "does a matching rule exist in that chain") {
		return true
	}
	if strings.Contains(msg, "No such file or directory") {
		return true
	}
	return errors.Is(err, exec.ErrNotFound)
}

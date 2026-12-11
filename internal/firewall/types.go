package firewall

import (
	"kvm/internal/logging"
)

// logger carries the firewall subsystem scope so rule rewrites stay traceable
// in the host log stream.
var logger = logging.GetSubsystemLogger("firewall")

type FirewallConfig struct {
	Base         FirewallBaseRule   `json:"base"`
	Rules        []FirewallRule     `json:"rules"`
	PortForwards []FirewallPortRule `json:"portForwards"`
}
type FirewallBaseRule struct {
	InputPolicy   string `json:"inputPolicy"`
	OutputPolicy  string `json:"outputPolicy"`
	ForwardPolicy string `json:"forwardPolicy"`
}
type FirewallRule struct {
	Chain           string   `json:"chain"`
	SourceIP        string   `json:"sourceIP"`
	SourcePort      *int     `json:"sourcePort,omitempty"`
	Protocols       []string `json:"protocols"`
	DestinationIP   string   `json:"destinationIP"`
	DestinationPort *int     `json:"destinationPort,omitempty"`
	Action          string   `json:"action"`
	Comment         string   `json:"comment"`
}
type FirewallPortRule struct {
	Chain           string   `json:"chain,omitempty"`
	Managed         *bool    `json:"managed,omitempty"`
	SourcePort      int      `json:"sourcePort"`
	Protocols       []string `json:"protocols"`
	DestinationIP   string   `json:"destinationIP"`
	DestinationPort int      `json:"destinationPort"`
	Comment         string   `json:"comment"`
}

const (
	firewallChainInput   = "KVM_UI_INPUT"
	firewallChainOutput  = "KVM_UI_OUTPUT"
	firewallChainForward = "KVM_UI_FORWARD"

	firewallChainNatPrerouting  = "KVM_UI_PREROUTING"
	firewallChainNatPostrouting = "KVM_UI_POSTROUTING"

	firewallNatOutputCommentPrefix = "KVM_UI_PF"
)

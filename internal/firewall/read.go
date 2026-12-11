package firewall

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

type iptablesParsedRule struct {
	chain    string
	srcIP    string
	dstIP    string
	proto    string
	sport    *int
	dport    *int
	toPorts  *int
	jump     string
	inIface  string
	outIface string
	ctstate  string
	toDest   string
	comment  string
}

func ReadFirewallConfigFromSystem() (*FirewallConfig, error) {
	if _, err := exec.LookPath("iptables"); err != nil {
		return nil, fmt.Errorf("iptables not found: %w", err)
	}

	inputLines, exists, err := iptablesChainSpecLines("filter", firewallChainInput)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}

	outputLines, _, err := iptablesChainSpecLines("filter", firewallChainOutput)
	if err != nil {
		return nil, err
	}
	forwardLines, _, err := iptablesChainSpecLines("filter", firewallChainForward)
	if err != nil {
		return nil, err
	}

	preroutingLines, _, err := iptablesChainSpecLines("nat", firewallChainNatPrerouting)
	if err != nil {
		return nil, err
	}
	systemPreroutingLines, _, err := iptablesChainSpecLines("nat", "PREROUTING")
	if err != nil {
		return nil, err
	}
	natOutputLines, _, err := iptablesChainSpecLines("nat", "OUTPUT")
	if err != nil {
		return nil, err
	}

	inputRules := parseIptablesSpecLines(inputLines)
	outputRules := parseIptablesSpecLines(outputLines)
	forwardRules := parseIptablesSpecLines(forwardLines)
	preroutingRules := parseIptablesSpecLines(preroutingLines)
	systemPreroutingRules := parseIptablesSpecLines(systemPreroutingLines)
	natOutputRules := parseIptablesSpecLines(natOutputLines)

	// Detect if default policies are disabled by checking for our comment
	inputHasComment := false
	for _, r := range inputRules {
		if r.comment == "picokvm-firewall-default-policy" {
			inputHasComment = true
			break
		}
	}
	outputHasComment := false
	for _, r := range outputRules {
		if r.comment == "picokvm-firewall-default-policy" {
			outputHasComment = true
			break
		}
	}
	forwardHasComment := false
	for _, r := range forwardRules {
		if r.comment == "picokvm-firewall-default-policy" {
			forwardHasComment = true
			break
		}
	}

	inputPolicy := chainDefaultPolicy(inputRules)
	if !inputHasComment {
		inputPolicy = "disabled"
	}
	outputPolicy := chainDefaultPolicy(outputRules)
	if !outputHasComment {
		outputPolicy = "disabled"
	}
	forwardPolicy := chainDefaultPolicy(forwardRules)
	if !forwardHasComment {
		forwardPolicy = "disabled"
	}

	base := FirewallBaseRule{
		InputPolicy:   inputPolicy,
		OutputPolicy:  outputPolicy,
		ForwardPolicy: forwardPolicy,
	}
	inputRules = stripDefaultPolicyRule(inputRules)
	outputRules = stripDefaultPolicyRule(outputRules)
	forwardRules = stripDefaultPolicyRule(forwardRules)

	portForwards := make([]FirewallPortRule, 0)
	portForwards = append(portForwards, parsePortForwardsFromNat(preroutingRules)...)
	portForwards = append(portForwards, parsePortForwardsFromSystemPrerouting(systemPreroutingRules)...)
	portForwards = append(portForwards, parsePortForwardsFromNatOutput(natOutputRules)...)
	portForwards = append(portForwards, parsePortForwardsFromSystemNatOutput(natOutputRules)...)
	forwardRules = filterAutoForwardRules(forwardRules, portForwards)

	commRules := make([]FirewallRule, 0)
	commRules = append(commRules, parseCommRulesFromChain("input", inputRules)...)
	commRules = append(commRules, parseCommRulesFromChain("output", outputRules)...)
	commRules = append(commRules, parseCommRulesFromChain("forward", forwardRules)...)

	commRules = groupFirewallRules(commRules)
	portForwards = groupPortForwards(portForwards)

	return &FirewallConfig{
		Base:         base,
		Rules:        commRules,
		PortForwards: portForwards,
	}, nil
}
func iptablesChainSpecLines(table, chain string) ([]string, bool, error) {
	out, err := iptablesOutput(table, "-S", chain)
	if err == nil {
		lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
		res := make([]string, 0, len(lines))
		for _, l := range lines {
			l = strings.TrimSpace(l)
			if l == "" {
				continue
			}
			if strings.HasPrefix(l, "-A ") {
				res = append(res, l)
			}
		}
		return res, true, nil
	}

	msg := err.Error()
	if isIptablesTableMissingErr(err) {
		return nil, false, nil
	}
	if strings.Contains(msg, "No chain/target/match by that name") || strings.Contains(msg, "No such file") {
		return nil, false, nil
	}

	return nil, false, err
}
func parseIptablesSpecLines(lines []string) []iptablesParsedRule {
	out := make([]iptablesParsedRule, 0, len(lines))
	for _, line := range lines {
		tokens, err := splitShellLike(line)
		if err != nil {
			continue
		}
		r := parseIptablesTokens(tokens)
		if r.chain == "" {
			continue
		}
		out = append(out, r)
	}
	return out
}
func parseIptablesTokens(tokens []string) iptablesParsedRule {
	var r iptablesParsedRule
	for i := 0; i < len(tokens); i++ {
		switch tokens[i] {
		case "-A":
			if i+1 < len(tokens) {
				r.chain = tokens[i+1]
				i++
			}
		case "-s":
			if i+1 < len(tokens) {
				r.srcIP = tokens[i+1]
				i++
			}
		case "-d":
			if i+1 < len(tokens) {
				r.dstIP = tokens[i+1]
				i++
			}
		case "-p":
			if i+1 < len(tokens) {
				r.proto = strings.ToLower(strings.TrimSpace(tokens[i+1]))
				i++
			}
		case "--sport", "--source-port":
			if i+1 < len(tokens) {
				if v, err := strconv.Atoi(tokens[i+1]); err == nil {
					r.sport = &v
				}
				i++
			}
		case "--dport", "--destination-port":
			if i+1 < len(tokens) {
				if v, err := strconv.Atoi(tokens[i+1]); err == nil {
					r.dport = &v
				}
				i++
			}
		case "-j":
			if i+1 < len(tokens) {
				r.jump = strings.ToUpper(strings.TrimSpace(tokens[i+1]))
				i++
			}
		case "-i":
			if i+1 < len(tokens) {
				r.inIface = tokens[i+1]
				i++
			}
		case "-o":
			if i+1 < len(tokens) {
				r.outIface = tokens[i+1]
				i++
			}
		case "--ctstate":
			if i+1 < len(tokens) {
				r.ctstate = tokens[i+1]
				i++
			}
		case "--to-destination":
			if i+1 < len(tokens) {
				r.toDest = tokens[i+1]
				i++
			}
		case "--to-ports":
			if i+1 < len(tokens) {
				if v, err := strconv.Atoi(tokens[i+1]); err == nil {
					r.toPorts = &v
				}
				i++
			}
		case "--comment":
			if i+1 < len(tokens) {
				r.comment = tokens[i+1]
				i++
			}
		}
	}
	return r
}
func chainDefaultPolicy(rules []iptablesParsedRule) string {
	for i := len(rules) - 1; i >= 0; i-- {
		r := rules[i]
		if isUnconditionalDefaultRule(r) {
			switch r.jump {
			case "ACCEPT":
				return "accept"
			case "DROP":
				return "drop"
			case "REJECT":
				return "reject"
			}
		}
	}
	return "accept"
}
func stripDefaultPolicyRule(rules []iptablesParsedRule) []iptablesParsedRule {
	out := make([]iptablesParsedRule, 0, len(rules))
	for i := 0; i < len(rules); i++ {
		if isUnconditionalDefaultRule(rules[i]) {
			continue
		}
		out = append(out, rules[i])
	}
	return out
}
func isUnconditionalDefaultRule(r iptablesParsedRule) bool {
	if r.jump != "ACCEPT" && r.jump != "DROP" && r.jump != "REJECT" {
		return false
	}
	// Check if this is our marked default policy rule
	if r.comment == "picokvm-firewall-default-policy" {
		return true
	}
	// Check if source or destination are set to specific values (not "any" or "0.0.0.0/0")
	srcIsAny := r.srcIP == "" || r.srcIP == "0.0.0.0/0"
	dstIsAny := r.dstIP == "" || r.dstIP == "0.0.0.0/0"
	if !srcIsAny || !dstIsAny {
		return false
	}
	if r.proto != "" || r.sport != nil || r.dport != nil {
		return false
	}
	if r.inIface != "" || r.outIface != "" || r.ctstate != "" || r.toDest != "" {
		return false
	}
	if strings.TrimSpace(r.comment) != "" {
		return false
	}
	return true
}
func parsePortForwardsFromNat(prerouting []iptablesParsedRule) []FirewallPortRule {
	out := make([]FirewallPortRule, 0)
	for _, r := range prerouting {
		if r.dport == nil || r.proto == "" {
			continue
		}
		switch r.jump {
		case "DNAT":
			dstIP, dstPort := parseToDestination(r.toDest)
			if dstIP == "" || dstPort == 0 {
				continue
			}
			out = append(out, FirewallPortRule{
				Chain:           "prerouting",
				Managed:         boolPtr(true),
				SourcePort:      *r.dport,
				Protocols:       []string{r.proto},
				DestinationIP:   dstIP,
				DestinationPort: dstPort,
				Comment:         r.comment,
			})
		case "REDIRECT":
			if r.toPorts == nil {
				continue
			}
			out = append(out, FirewallPortRule{
				Chain:           "prerouting_redirect",
				Managed:         boolPtr(true),
				SourcePort:      *r.dport,
				Protocols:       []string{r.proto},
				DestinationIP:   "0.0.0.0",
				DestinationPort: *r.toPorts,
				Comment:         r.comment,
			})
		default:
			continue
		}
	}
	return out
}
func parsePortForwardsFromSystemPrerouting(rules []iptablesParsedRule) []FirewallPortRule {
	out := make([]FirewallPortRule, 0)
	for _, r := range rules {
		if r.chain != "PREROUTING" {
			continue
		}
		if r.dport == nil || r.proto == "" {
			continue
		}
		switch r.jump {
		case "DNAT":
			dstIP, dstPort := parseToDestination(r.toDest)
			if dstIP == "" || dstPort == 0 {
				continue
			}
			out = append(out, FirewallPortRule{
				Chain:           "prerouting",
				Managed:         boolPtr(false),
				SourcePort:      *r.dport,
				Protocols:       []string{r.proto},
				DestinationIP:   dstIP,
				DestinationPort: dstPort,
				Comment:         r.comment,
			})
		case "REDIRECT":
			if r.toPorts == nil {
				continue
			}
			out = append(out, FirewallPortRule{
				Chain:           "prerouting_redirect",
				Managed:         boolPtr(false),
				SourcePort:      *r.dport,
				Protocols:       []string{r.proto},
				DestinationIP:   "0.0.0.0",
				DestinationPort: *r.toPorts,
				Comment:         r.comment,
			})
		default:
			continue
		}
	}
	return out
}
func parsePortForwardsFromNatOutput(rules []iptablesParsedRule) []FirewallPortRule {
	out := make([]FirewallPortRule, 0)
	for _, r := range rules {
		if r.chain != "OUTPUT" {
			continue
		}
		if r.jump != "REDIRECT" {
			continue
		}
		if r.dport == nil || r.toPorts == nil {
			continue
		}
		if r.proto == "" {
			continue
		}
		if strings.TrimSpace(r.comment) != firewallNatOutputCommentPrefix && !strings.HasPrefix(strings.TrimSpace(r.comment), firewallNatOutputCommentPrefix+":") {
			continue
		}
		comment := parseManagedPortForwardComment(r.comment)
		out = append(out, FirewallPortRule{
			Chain:           "output",
			Managed:         boolPtr(true),
			SourcePort:      *r.dport,
			Protocols:       []string{r.proto},
			DestinationIP:   "0.0.0.0",
			DestinationPort: *r.toPorts,
			Comment:         comment,
		})
	}
	return out
}
func parsePortForwardsFromSystemNatOutput(rules []iptablesParsedRule) []FirewallPortRule {
	out := make([]FirewallPortRule, 0)
	for _, r := range rules {
		if r.chain != "OUTPUT" {
			continue
		}
		if r.jump != "REDIRECT" {
			continue
		}
		if r.dport == nil || r.toPorts == nil {
			continue
		}
		if r.proto == "" {
			continue
		}
		if strings.TrimSpace(r.comment) == firewallNatOutputCommentPrefix || strings.HasPrefix(strings.TrimSpace(r.comment), firewallNatOutputCommentPrefix+":") {
			continue
		}
		out = append(out, FirewallPortRule{
			Chain:           "output",
			Managed:         boolPtr(false),
			SourcePort:      *r.dport,
			Protocols:       []string{r.proto},
			DestinationIP:   "0.0.0.0",
			DestinationPort: *r.toPorts,
			Comment:         r.comment,
		})
	}
	return out
}
func parseManagedPortForwardComment(s string) string {
	t := strings.TrimSpace(s)
	if t == firewallNatOutputCommentPrefix {
		return ""
	}
	if strings.HasPrefix(t, firewallNatOutputCommentPrefix+":") {
		return strings.TrimPrefix(t, firewallNatOutputCommentPrefix+":")
	}
	return ""
}
func parseToDestination(toDest string) (string, int) {
	t := strings.TrimSpace(toDest)
	if t == "" {
		return "", 0
	}
	if strings.Contains(t, ":") {
		parts := strings.Split(t, ":")
		if len(parts) < 2 {
			return "", 0
		}
		portStr := parts[len(parts)-1]
		ip := strings.Join(parts[:len(parts)-1], ":")
		p, err := strconv.Atoi(portStr)
		if err != nil || p < 1 || p > 65535 {
			return "", 0
		}
		return ip, p
	}
	return "", 0
}
func filterAutoForwardRules(forward []iptablesParsedRule, portForwards []FirewallPortRule) []iptablesParsedRule {
	if len(portForwards) == 0 || len(forward) == 0 {
		return forward
	}
	keys := make(map[string]struct{}, len(portForwards))
	for _, pf := range portForwards {
		for _, p := range pf.Protocols {
			switch strings.ToLower(strings.TrimSpace(pf.Chain)) {
			case "output", "prerouting_redirect":
				continue
			}
			if isLocalRedirectDestination(pf.DestinationIP) {
				continue
			}
			keys[fmt.Sprintf("%s|%d|%s|%s", pf.DestinationIP, pf.DestinationPort, strings.ToLower(p), pf.Comment)] = struct{}{}
		}
	}

	out := make([]iptablesParsedRule, 0, len(forward))
	for _, r := range forward {
		if r.jump == "ACCEPT" && strings.Contains(r.ctstate, "NEW,ESTABLISHED,RELATED") && r.dstIP != "" && r.dport != nil && r.proto != "" {
			if _, ok := keys[fmt.Sprintf("%s|%d|%s|%s", r.dstIP, *r.dport, strings.ToLower(r.proto), r.comment)]; ok {
				continue
			}
		}
		out = append(out, r)
	}
	return out
}
func parseCommRulesFromChain(chain string, rules []iptablesParsedRule) []FirewallRule {
	out := make([]FirewallRule, 0)
	for _, r := range rules {
		if isInternalAcceptRule(chain, r) {
			continue
		}
		// Skip unconditional default rules (default policy)
		if isUnconditionalDefaultRule(r) {
			continue
		}

		action := strings.ToLower(r.jump)
		if action != "accept" && action != "drop" && action != "reject" {
			continue
		}
		protos := []string{"any"}
		if r.proto != "" {
			protos = []string{r.proto}
		}

		src := r.srcIP
		dst := r.dstIP
		if src == "0.0.0.0/0" {
			src = ""
		}
		if dst == "0.0.0.0/0" {
			dst = ""
		}

		out = append(out, FirewallRule{
			Chain:           chain,
			SourceIP:        src,
			SourcePort:      r.sport,
			Protocols:       protos,
			DestinationIP:   dst,
			DestinationPort: r.dport,
			Action:          action,
			Comment:         r.comment,
		})
	}
	return out
}
func isInternalAcceptRule(chain string, r iptablesParsedRule) bool {
	if r.jump != "ACCEPT" {
		return false
	}
	if chain == "input" && r.inIface == "lo" {
		return true
	}
	if chain == "output" && r.outIface == "lo" {
		return true
	}
	if strings.Contains(r.ctstate, "ESTABLISHED") && strings.Contains(r.ctstate, "RELATED") {
		return true
	}
	return false
}

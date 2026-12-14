package firewall

import (
	"strconv"
	"strings"
)

func groupFirewallRules(in []FirewallRule) []FirewallRule {
	type key struct {
		chain string
		src   string
		dst   string
		sport string
		dport string
		act   string
		cmt   string
	}

	out := make([]FirewallRule, 0)
	index := make(map[key]int)
	for _, r := range in {
		k := key{
			chain: r.Chain,
			src:   r.SourceIP,
			dst:   r.DestinationIP,
			act:   r.Action,
			cmt:   r.Comment,
		}
		if r.SourcePort != nil {
			k.sport = strconv.Itoa(*r.SourcePort)
		}
		if r.DestinationPort != nil {
			k.dport = strconv.Itoa(*r.DestinationPort)
		}

		if idx, ok := index[k]; ok {
			if len(out[idx].Protocols) == 1 && out[idx].Protocols[0] == "any" {
				continue
			}
			if len(r.Protocols) == 1 && r.Protocols[0] == "any" {
				out[idx].Protocols = []string{"any"}
				continue
			}
			out[idx].Protocols = appendUnique(out[idx].Protocols, r.Protocols...)
			continue
		}

		index[k] = len(out)
		out = append(out, r)
	}
	return out
}
func groupPortForwards(in []FirewallPortRule) []FirewallPortRule {
	type key struct {
		chain   string
		managed string
		srcPort int
		dstIP   string
		dstPort int
		cmt     string
	}

	out := make([]FirewallPortRule, 0)
	index := make(map[key]int)
	for _, r := range in {
		managed := "true"
		if r.Managed != nil && !*r.Managed {
			managed = "false"
		}
		k := key{
			chain:   r.Chain,
			managed: managed,
			srcPort: r.SourcePort,
			dstIP:   r.DestinationIP,
			dstPort: r.DestinationPort,
			cmt:     r.Comment,
		}
		if idx, ok := index[k]; ok {
			out[idx].Protocols = appendUnique(out[idx].Protocols, r.Protocols...)
			continue
		}
		index[k] = len(out)
		out = append(out, r)
	}
	return out
}
func appendUnique(dst []string, items ...string) []string {
	set := make(map[string]struct{}, len(dst))
	for _, v := range dst {
		set[v] = struct{}{}
	}
	for _, v := range items {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "" {
			continue
		}
		if _, ok := set[v]; ok {
			continue
		}
		set[v] = struct{}{}
		dst = append(dst, v)
	}
	return dst
}

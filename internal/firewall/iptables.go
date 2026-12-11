package firewall

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

func ensureChain(table, chain string) error {
	if err := iptables(table, "-nL", chain); err == nil {
		return nil
	}

	err := iptables(table, "-N", chain)
	if err == nil {
		return nil
	}

	if strings.Contains(err.Error(), "Chain already exists") {
		return nil
	}

	return err
}
func ensureJump(table, fromChain, toChain string) error {
	checkErr := iptables(table, "-C", fromChain, "-j", toChain)
	if checkErr == nil {
		return nil
	}

	return iptables(table, "-I", fromChain, "1", "-j", toChain)
}
func iptables(table string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	allArgs := append([]string{}, args...)
	cmd := exec.CommandContext(ctx, "iptables", append([]string{"-t", table}, allArgs...)...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("iptables timeout: %s", strings.Join(append([]string{"-t", table}, allArgs...), " "))
	}
	return fmt.Errorf("iptables failed: %s: %w: %s", strings.Join(append([]string{"-t", table}, allArgs...), " "), err, strings.TrimSpace(string(out)))
}
func sysctlWrite(key, value string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "sysctl", "-w", fmt.Sprintf("%s=%s", key, value))
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	return fmt.Errorf("sysctl failed: %w: %s", err, strings.TrimSpace(string(out)))
}
func iptablesOutput(table string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "iptables", append([]string{"-t", table}, args...)...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", fmt.Errorf("iptables timeout: %s", strings.Join(append([]string{"-t", table}, args...), " "))
	}
	return "", fmt.Errorf("iptables failed: %s: %w: %s", strings.Join(append([]string{"-t", table}, args...), " "), err, strings.TrimSpace(string(out)))
}
func splitShellLike(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	inQuote := false
	quoteChar := byte(0)
	esc := false

	b := []byte(strings.TrimSpace(s))
	for i := 0; i < len(b); i++ {
		ch := b[i]
		if esc {
			cur.WriteByte(ch)
			esc = false
			continue
		}
		if ch == '\\' {
			esc = true
			continue
		}
		if inQuote {
			if ch == quoteChar {
				inQuote = false
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = true
			quoteChar = ch
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if esc {
		return nil, fmt.Errorf("unterminated escape")
	}
	if inQuote {
		return nil, fmt.Errorf("unterminated quote")
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out, nil
}
func boolPtr(v bool) *bool {
	return &v
}

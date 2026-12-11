// TOTP primitives: secret generation, the RFC 6238 code the
// authenticator app computes, and the single-use recovery codes.

package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// totpIssuer groups the entry inside the authenticator app and must match
	// the label prefix of the otpauth URI, or the app shows two entries.
	totpIssuer = "Luckfox KVM"
	// totpDigits is the code length every authenticator app displays.
	totpDigits = 6
	// totpPeriod is the RFC 6238 time step, in seconds.
	totpPeriod = 30
	// totpSkewSteps is how many time steps before and after "now" are accepted
	// so a phone and a device whose clocks differ by a few seconds still agree.
	totpSkewSteps = 1
	// totpSecretBytes is the entropy of a freshly generated secret.
	totpSecretBytes = 20
	// recoveryCodeCount is how many single-use codes are handed out when the
	// second factor is enrolled. Losing the phone would otherwise brick the
	// device: there is usually nobody on site to reset it.
	recoveryCodeCount = 10
	// recoveryCodeBytes is the entropy of one recovery code (10 hex chars).
	recoveryCodeBytes = 5
)

// errInvalidRecoveryCode is returned when a recovery code matches none of the
// stored hashes.

var errInvalidRecoveryCode = errors.New("invalid recovery code")

// totpSecretEncoding is the unpadded upper-case base32 the authenticator apps
// expect. Padding is tolerated by some apps and rejected by others, so it is
// never emitted.

var totpSecretEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// generateTOTPSecret returns a fresh base32 secret with no padding.

func GenerateTOTPSecret() (string, error) {
	buf := make([]byte, totpSecretBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate totp secret: %w", err)
	}
	return totpSecretEncoding.EncodeToString(buf), nil
}

// decodeTOTPSecret parses a secret, tolerating case and padding differences
// introduced by a user who typed it from the screen instead of scanning it.

func DecodeTOTPSecret(secret string) ([]byte, error) {
	normalized := strings.ToUpper(strings.TrimSpace(secret))
	normalized = strings.TrimRight(normalized, "=")
	if normalized == "" {
		return nil, errors.New("empty totp secret")
	}
	return totpSecretEncoding.DecodeString(normalized)
}

// totpProvisioningURI builds the otpauth URI an authenticator app consumes.
// The QR code the UI renders must carry this whole URI: a bare secret is not a
// valid QR payload and the apps reject it.

func TotpProvisioningURI(secret, account string) string {
	params := url.Values{}
	params.Set("secret", secret)
	params.Set("issuer", totpIssuer)
	params.Set("algorithm", "SHA1")
	params.Set("digits", strconv.Itoa(totpDigits))
	params.Set("period", strconv.Itoa(totpPeriod))
	// ':' stays literal inside a path segment, spaces become %20.
	return "otpauth://totp/" + url.PathEscape(totpIssuer+":"+account) + "?" + params.Encode()
}

// hotpCode returns the six digit code for one time step (RFC 4226 dynamic
// truncation over HMAC-SHA1). This is exactly what the phone app computes, so
// both sides only need the same key and the same step.

func HotpCode(key []byte, step uint64) string {
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], step)

	mac := hmac.New(sha1.New, key)
	mac.Write(counter[:])
	sum := mac.Sum(nil)

	offset := sum[len(sum)-1] & 0x0f
	truncated := (uint32(sum[offset]&0x7f) << 24) |
		(uint32(sum[offset+1]) << 16) |
		(uint32(sum[offset+2]) << 8) |
		uint32(sum[offset+3])

	return fmt.Sprintf("%06d", truncated%1_000_000)
}

// verifyTOTP reports whether code is valid for the current time step, plus or
// minus totpSkewSteps. It returns the step that matched so the caller can
// persist it as a replay guard: without one, the same code could be replayed
// for the rest of its window.
//
// lastAccepted is the highest step already consumed; every step at or below it
// is refused, which is what makes a code single-use.

func (a *Authenticator) VerifyTOTP(secret, code string, lastAccepted int64, now time.Time) (int64, bool) {
	code = strings.TrimSpace(code)
	if len(code) != totpDigits {
		return 0, false
	}

	key, err := DecodeTOTPSecret(secret)
	if err != nil {
		return 0, false
	}

	current := now.Unix() / totpPeriod
	for offset := int64(-totpSkewSteps); offset <= totpSkewSteps; offset++ {
		step := current + offset
		if step <= lastAccepted {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(HotpCode(key, uint64(step))), []byte(code)) == 1 {
			return step, true
		}
	}

	return 0, false
}

// hashRecoveryCode returns the value stored in the config file. Only the hash
// is kept: a config file that leaks must not hand out ready-to-use codes.

func HashRecoveryCode(code string) string {
	sum := sha256.Sum256([]byte(NormalizeRecoveryCode(code)))
	return hex.EncodeToString(sum[:])
}

// normalizeRecoveryCode strips the separators and case a user may copy along
// with the code, so "abcd-efgh" and "ABCDEFGH" are the same code.

func NormalizeRecoveryCode(code string) string {
	replacer := strings.NewReplacer("-", "", " ", "", "\t", "")
	return strings.ToLower(replacer.Replace(code))
}

// generateRecoveryCodes returns the codes to show the user once, and the
// hashes to persist.

func GenerateRecoveryCodes() (codes []string, hashes []string, err error) {
	codes = make([]string, 0, recoveryCodeCount)
	hashes = make([]string, 0, recoveryCodeCount)

	for i := 0; i < recoveryCodeCount; i++ {
		buf := make([]byte, recoveryCodeBytes)
		if _, err := rand.Read(buf); err != nil {
			return nil, nil, fmt.Errorf("generate recovery code: %w", err)
		}
		raw := hex.EncodeToString(buf)
		codes = append(codes, raw[:len(raw)/2]+"-"+raw[len(raw)/2:])
		hashes = append(hashes, HashRecoveryCode(raw))
	}

	return codes, hashes, nil
}

// consumeRecoveryCode removes the matching hash and returns the remaining
// ones. Each code works exactly once.

func (a *Authenticator) ConsumeRecoveryCode(hashes []string, code string) ([]string, error) {
	if NormalizeRecoveryCode(code) == "" {
		return hashes, errInvalidRecoveryCode
	}

	want := HashRecoveryCode(code)
	for i, stored := range hashes {
		if subtle.ConstantTimeCompare([]byte(stored), []byte(want)) == 1 {
			return append(append([]string{}, hashes[:i]...), hashes[i+1:]...), nil
		}
	}

	return hashes, errInvalidRecoveryCode
}

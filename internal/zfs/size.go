package zfs

import (
	"fmt"
	"math/big"
	"regexp"
	"strings"
)

var sizePattern = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)\s*(?:([KMGTPE])(?:I?B)?|B)?$`)

// ParseSize uses binary units as in ZFS. Round a fractional target up so
// the reported range never falls short. Keep large integer targets exact.
func ParseSize(s string) (int64, error) {
	m := sizePattern.FindStringSubmatch(strings.ToUpper(strings.TrimSpace(s)))
	if m == nil || len(m[1]) > 64 {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	n, ok := new(big.Rat).SetString(m[1])
	if !ok {
		return 0, fmt.Errorf("invalid number %q", s)
	}
	scale := uint(10 * strings.Index(" KMGTPE", m[2]))
	bytes := new(big.Int).Lsh(n.Num(), scale)
	rem := new(big.Int)
	bytes.QuoRem(bytes, n.Denom(), rem)
	if rem.Sign() != 0 {
		bytes.Add(bytes, big.NewInt(1))
	}
	if !bytes.IsInt64() {
		return 0, fmt.Errorf("size out of range %q", s)
	}
	return bytes.Int64(), nil
}

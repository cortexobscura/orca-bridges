package bridge

import (
	"crypto/pbkdf2"
	"crypto/sha256"
	"fmt"
	"math/big"
	"slices"
	"strings"

	"github.com/cortexobscura/orca-bridges/peer/internal/engine"
)

const (
	// codeDigits is the length of the code, see "why the code is so long" in the README.
	codeDigits = 30
	codeGroups = codeDigits / 5
	// codeRounds makes each try of an attacker cost a million hashes, and the owner less
	// than a second.
	codeRounds = 1 << 20
)

// code is what both owners compare. It is the same on both sides only when both see the
// same four keys, and the same bot with the same owner.
func code(k engine.Keys, rounds int) string {
	bots := []string{k.Self + "/" + k.People[0], k.Peer + "/" + k.People[1]}
	slices.Sort(bots)
	// An error is only possible for a wrong length or hash.
	sum, err := pbkdf2.Key(sha256.New, strings.Join(bots, "\n"), []byte("orca-peer pairing code, version 1"), rounds, sha256.Size)
	if err != nil {
		panic(err)
	}
	limit := new(big.Int).Exp(big.NewInt(10), big.NewInt(codeDigits), nil)
	digits := fmt.Sprintf("%0*d", codeDigits, new(big.Int).Mod(new(big.Int).SetBytes(sum), limit))
	var groups []string
	for part := range slices.Chunk([]byte(digits), 5) {
		groups = append(groups, string(part))
	}
	return strings.Join(groups, " ")
}

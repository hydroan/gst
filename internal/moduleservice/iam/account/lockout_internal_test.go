package serviceiamaccount

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAddressKey pins what a client is counted by: an IPv6 one by its /64, an
// IPv4 one by its address however the address is written, and the clients a
// request tells no address of as one.
func TestAddressKey(t *testing.T) {
	for clientIP, want := range map[string]string{
		"2001:db8:1:2::7":      "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::9": "2001:db8:1:2::/64",
		"fe80::1%eth0":         "fe80::/64",
		"198.51.100.7":         "198.51.100.7",
		"::ffff:198.51.100.7":  "198.51.100.7",
		"":                     "unknown",
		"not-an-address":       "unknown",
	} {
		require.Equal(t, want, addressKey(clientIP), "the key of %q", clientIP)
	}
}

package serviceiamaccount

import (
	"net/netip"

	"github.com/hydroan/gst"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/moduleservice/iam/iamconfig"
	serviceiamsession "github.com/hydroan/gst/internal/moduleservice/iam/session"
)

// This file holds the failed logins a later login is refused for: the scopes
// they are counted in and the limit of each, and the address a client is
// counted by. The limit and the window are keys of the section [iam] (see
// iamconfig.IAM).
//
// A failed login is counted three times, each count running out with the
// window its first failure opened:
//
//   - From one address against one account, up to login_failure_limit.
//     Past it that address is refused for that account, in the words of a
//     wrong password. It is what stops a client guessing at a password, and
//     it stops nobody else: the owner of the account still logs in from an
//     address of their own.
//   - Against one account from every address together, up to
//     loginFailureTotalFactor times the limit. Past it the account is refused
//     from everywhere, again in the words of a wrong password. It bounds the
//     guesses spread over many addresses, which the count above never sees
//     enough of from any one.
//   - From one address against every account together, up to the same
//     total. Past it the address is refused whatever it asks for, and told
//     so. It bounds the one password tried against many accounts.
//
// A refusal for an account is worded exactly like a wrong password, and
// deliberately so. Saying "locked" instead would answer a question the caller
// has no right to ask: whether the account exists. The refusal of an address
// says what it is, since it describes the client alone.

const (
	// loginFailureTotalFactor is how many times the limit of one address
	// against one account either total allows. An address has to spend its
	// limit against one account that many times over, or as many addresses
	// theirs, before a total refuses anyone, so the limit of the pair is what
	// a client mistyping a password meets, and a total what an attack does.
	loginFailureTotalFactor = 4

	// addressPrefixBits is the prefix an IPv6 client is counted by.
	addressPrefixBits = 64
)

// tooManyLoginFailures reports whether the scope address and username name
// has as many failed logins on record as refuse the next: the logins from
// address into username; with an empty address, every login into username;
// with an empty username, every login from address.
func tooManyLoginFailures(ctx *gst.ServiceContext, address, username string) bool {
	failures := serviceiamsession.Store.LoginFailures(ctx, address, username)
	// A total is held to loginFailureTotalFactor times the limit. The count
	// is divided rather than the limit multiplied, which a limit of any size
	// stands without overflowing.
	if address == "" || username == "" {
		failures /= loginFailureTotalFactor
	}
	return failures >= config.Get[iamconfig.IAM]().LoginFailureLimit
}

// recordLoginFailure counts one failed login from address against username in
// the scopes a login is refused by: the two of them together, the address,
// and, for an account that exists, the account.
//
// The total of an account counts only the attempts against one that exists.
// Counting the rest would keep a key per username anyone invents, and the
// account being guessed at is the only one that total protects anyway. The
// two counts of the address take the names without an account like the
// others, a password tried against many names being what they bound; they
// stay bounded all the same, an address past its total being refused before
// it adds a name.
func recordLoginFailure(ctx *gst.ServiceContext, address, username string, accountExists bool) {
	window := config.Get[iamconfig.IAM]().LoginFailureWindow
	serviceiamsession.Store.RecordLoginFailure(ctx, address, username, window)
	serviceiamsession.Store.RecordLoginFailure(ctx, address, "", window)
	if accountExists {
		serviceiamsession.Store.RecordLoginFailure(ctx, "", username, window)
	}
}

// addressKey returns what the client at clientIP is counted by: the /64
// prefix of an IPv6 address, "2001:db8:1:2::/64" for "2001:db8:1:2::7", which
// a client is typically handed whole and may send from any address of, and
// the address itself for an IPv4 one, "198.51.100.7" for it and for
// "::ffff:198.51.100.7". The clients whose address the request does not tell
// are counted as one, "unknown".
//
// The rule is the one the framework's rate limiters key a client address by,
// written out here because the module is copied into projects and reaches
// only what the framework gives a project, which does not include it.
func addressKey(clientIP string) string {
	addr, err := netip.ParseAddr(clientIP)
	if err != nil {
		return "unknown"
	}
	if addr = addr.Unmap(); addr.Is4() {
		return addr.String()
	}
	return netip.PrefixFrom(addr.WithZone(""), addressPrefixBits).Masked().String()
}

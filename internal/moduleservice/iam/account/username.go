package serviceiamaccount

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/hydroan/gst"
)

// maxUsernameLength is the most characters a username holds: the width of
// the column the users table keeps it in (see modeliamuser.User), which MySQL
// and PostgreSQL count in characters.
const maxUsernameLength = 50

// NormalizeUsername returns username without the whitespace around it, the
// form the module stores a username in and looks one up by.
func NormalizeUsername(username string) string {
	return strings.TrimSpace(username)
}

// ValidateUsername reports whether username, normalized by NormalizeUsername,
// is one an account can be stored under: there is one, and it holds at most
// 50 characters. The error is the answer to give the client.
func ValidateUsername(username string) error {
	if username == "" {
		return gst.NewError(http.StatusBadRequest, usernameRequiredMsg)
	}
	if utf8.RuneCountInString(username) > maxUsernameLength {
		return gst.NewError(http.StatusBadRequest, usernameTooLongMsg)
	}
	return nil
}

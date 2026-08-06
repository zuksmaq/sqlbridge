package oracle

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// The scheme a connection string must carry, because the rewrite below is the
// only thing keeping the driver's timeouts off and it works on a URL.
const scheme = "oracle"

// The two options this package sets, spelled the way the driver's own
// documentation spells them.
const (
	socketTimeoutOption  = "TIMEOUT"
	connectTimeoutOption = "CONNECTION TIMEOUT"
)

// timeoutOptions is every spelling the driver reads a timeout from, upper-cased
// because it matches option names case-insensitively. A supplied string is
// stripped of all of them rather than having ours overwrite one of them: the
// driver applies whichever spelling it encounters last while ranging a map, so
// leaving a second spelling in place would make the policy a coin toss.
var timeoutOptions = map[string]bool{
	socketTimeoutOption:  true,
	"READ TIMEOUT":       true,
	"SOCKET TIMEOUT":     true,
	connectTimeoutOption: true,
	"CONNECT TIMEOUT":    true,
}

// driverDSN returns the connection string to dial: rewritten from dsn when a
// caller supplied one, and built from cfg's connection identity otherwise.
//
// Both paths converge here so that the driver's own timeouts are forced off
// either way. Configuration cannot reintroduce a driver-level timeout, which is
// the whole point of ADR-0003 and surprising enough to be documented on WithDSN.
//
// Two options are forced, not one. TIMEOUT is the socket read/write timeout that
// can fire ahead of the caller's deadline and has been reported to leave Oracle
// row locks unreleased. CONNECTION TIMEOUT governs establishing a connection
// alone, and the spec left open whether the driver would accept a zero there:
// it does, and reads it as no dial timeout, which leaves the dial bounded by the
// context database/sql passes into Connect. Neither is forced merely because its
// default is wrong today — the driver's current default for TIMEOUT is already
// zero — but so that neither a supplied connection string nor a future change of
// default can put one back.
func driverDSN(cfg Config, dsn string) (string, error) {
	if dsn == "" {
		dsn = cfg.dsn()
	}

	u, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("%w: parsing connection string: %w", ErrInvalidConfig, err)
	}
	if !strings.EqualFold(u.Scheme, scheme) {
		return "", fmt.Errorf("%w: the connection string must be a %s:// URL, because"+
			" this package enforces its timeout policy by rewriting one; a TNS connect"+
			" descriptor or a JDBC string cannot be rewritten and would silently run"+
			" without that policy", ErrInvalidConfig, scheme)
	}

	// url.URL.Query would discard a malformed pair rather than report it, and a
	// pair this package cannot read is a pair it cannot strip a timeout from.
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", fmt.Errorf("%w: parsing the connection string's options: %w",
			ErrInvalidConfig, err)
	}

	for key := range q {
		if timeoutOptions[strings.ToUpper(key)] {
			q.Del(key)
		}
	}
	q.Set(socketTimeoutOption, "0")
	q.Set(connectTimeoutOption, "0")

	u.RawQuery = q.Encode()
	return u.String(), nil
}

// dsn builds a connection string from c's connection identity, so that the
// timeout policy applied to it afterwards is this package's to set.
func (c Config) dsn() string {
	u := url.URL{
		Scheme: scheme,
		Host:   net.JoinHostPort(c.Host, strconv.Itoa(c.port())),
		Path:   "/" + c.Service,
	}
	if c.User != "" {
		u.User = url.UserPassword(c.User, c.Password)
	}
	return u.String()
}

package mssql

import (
	"fmt"
	"net"
	"net/url"
	"strconv"

	"github.com/microsoft/go-mssqldb/msdsn"
)

// driverConfig returns the driver configuration to dial: parsed from dsn when a
// caller supplied one, and built from cfg's connection identity otherwise.
//
// Both paths converge here so that the driver's own connection timeout is forced
// off either way. Configuration cannot reintroduce a driver-level timeout, which
// is the whole point of ADR-0003 and surprising enough to be documented on
// WithDSN. There is no string round-trip on the supplied path, so exotic
// parameters survive.
func driverConfig(cfg Config, dsn string) (msdsn.Config, error) {
	if dsn == "" {
		dsn = cfg.dsn()
	}

	parsed, err := msdsn.Parse(dsn)
	if err != nil {
		return msdsn.Config{}, fmt.Errorf("%w: parsing connection string: %w",
			ErrInvalidConfig, err)
	}

	// The driver's own documentation on this field reads "Use context for
	// timeouts", which is exactly the policy here. DialTimeout and KeepAlive are
	// left alone: database/sql passes the caller's context into Connect, so the
	// dial is bounded anyway, and a keepalive is not a timeout — it helps detect
	// a dead peer.
	parsed.ConnTimeout = 0

	return parsed, nil
}

// dsn builds a connection string from c's connection identity, so that the
// timeout policy applied to it afterwards is this package's to set.
func (c Config) dsn() string {
	u := url.URL{
		Scheme:   "sqlserver",
		Host:     net.JoinHostPort(c.Host, strconv.Itoa(c.port())),
		RawQuery: url.Values{"database": {c.Database}}.Encode(),
	}
	if c.User != "" {
		u.User = url.UserPassword(c.User, c.Password)
	}
	return u.String()
}

package oracle

import (
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	oracledriver "github.com/sijms/go-ora/v2"
)

// The timeout policy is the most important invariant in this design and it has
// no public observation point, which is why this test reaches inside the
// package rather than going through New.
func TestDriverDSNForcesTheTimeoutsOff(t *testing.T) {
	t.Parallel()

	const asksFor45s = "oracle://scott:tiger@db.example:1521/FREEPDB1?TIMEOUT=45&CONNECTION+TIMEOUT=45"

	// The premise: the driver does honour those parameters, so forcing them off
	// is not a no-op assertion.
	unforced, err := oracledriver.ParseConfig(asksFor45s)
	if err != nil {
		t.Fatalf("ParseConfig() = %v, want nil", err)
	}
	if unforced.SessionInfo.Timeout != 45*time.Second {
		t.Fatalf("premise broken: parsed Timeout = %v, want 45s", unforced.SessionInfo.Timeout)
	}
	if unforced.SessionInfo.ConnectTimeout != 45*time.Second {
		t.Fatalf("premise broken: parsed ConnectTimeout = %v, want 45s", unforced.SessionInfo.ConnectTimeout)
	}

	tests := map[string]struct {
		cfg Config
		dsn string
	}{
		"built from the configured fields": {
			cfg: Config{Host: "db.example", Service: "FREEPDB1", User: "scott", Password: "tiger"},
		},
		"supplied, and asking for both timeouts": {
			dsn: asksFor45s,
		},
		"supplied, and asking under the driver's other spellings": {
			dsn: "oracle://scott:tiger@db.example:1521/FREEPDB1?READ+TIMEOUT=45&CONNECT+TIMEOUT=45",
		},
		"supplied, and asking in lower case": {
			dsn: "oracle://scott:tiger@db.example:1521/FREEPDB1?socket+timeout=45&connection+timeout=45",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := driverDSN(tc.cfg, tc.dsn)
			if err != nil {
				t.Fatalf("driverDSN() = %v, want a connection string", err)
			}

			parsed, err := oracledriver.ParseConfig(got)
			if err != nil {
				t.Fatalf("ParseConfig() = %v, want nil", err)
			}
			if parsed.SessionInfo.Timeout != 0 {
				t.Errorf("Timeout = %v, want 0: context is the only authority",
					parsed.SessionInfo.Timeout)
			}
			if parsed.SessionInfo.ConnectTimeout != 0 {
				t.Errorf("ConnectTimeout = %v, want 0: context is the only authority",
					parsed.SessionInfo.ConnectTimeout)
			}
		})
	}
}

// A connection string this package cannot rewrite is one whose timeout policy it
// cannot enforce, and passing it through would silently reintroduce exactly the
// failure ADR-0003 exists to prevent.
func TestDriverDSNRejectsWhatItCannotEnforceTheTimeoutOn(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"a bare TNS connect descriptor": "(DESCRIPTION=(ADDRESS=(PROTOCOL=TCP)(HOST=db.example)" +
			"(PORT=1521))(CONNECT_DATA=(SERVICE_NAME=FREEPDB1)))",
		"a JDBC connection string": "jdbc:oracle:thin:@//db.example:1521/FREEPDB1",
		"an easy connect string":   "db.example:1521/FREEPDB1",
	}

	for name, dsn := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := driverDSN(Config{}, dsn)
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("driverDSN() = %v, want it to match ErrInvalidConfig", err)
			}
			if !strings.Contains(err.Error(), "oracle://") {
				t.Errorf("driverDSN() = %q, want it to say which shape is required", err)
			}
		})
	}
}

// Wallet, SSL and everything else the struct does not model are URL parameters,
// and the rewrite must leave them exactly as supplied.
func TestDriverDSNKeepsTheOtherOptions(t *testing.T) {
	t.Parallel()

	t.Run("the driver still reads the SSL options", func(t *testing.T) {
		t.Parallel()

		got, err := driverDSN(Config{}, "oracle://scott:tiger@db.example:1521/FREEPDB1"+
			"?SSL=TRUE&SSL+VERIFY=FALSE")
		if err != nil {
			t.Fatalf("driverDSN() = %v, want a connection string", err)
		}

		parsed, err := oracledriver.ParseConfig(got)
		if err != nil {
			t.Fatalf("ParseConfig() = %v, want nil", err)
		}
		if !parsed.SessionInfo.SSL {
			t.Error("SSL = false, want true: the rewrite dropped it")
		}
		if parsed.SessionInfo.SSLVerify {
			t.Error("SSL VERIFY = true, want false: the rewrite dropped it")
		}
	})

	t.Run("a wallet survives the rewrite", func(t *testing.T) {
		t.Parallel()

		// Asserted on the rewritten URL rather than through the driver, because
		// the driver reads a wallet's files as it parses and there are none to
		// read here.
		got, err := driverDSN(Config{}, "oracle://scott:tiger@db.example:1521/FREEPDB1"+
			"?WALLET=%2Fopt%2Fwallet&WALLET+PASSWORD=secret")
		if err != nil {
			t.Fatalf("driverDSN() = %v, want a connection string", err)
		}

		u, err := url.Parse(got)
		if err != nil {
			t.Fatalf("url.Parse() = %v, want nil", err)
		}

		q := u.Query()
		want := map[string]string{
			"WALLET":             "/opt/wallet",
			"WALLET PASSWORD":    "secret",
			"TIMEOUT":            "0",
			"CONNECTION TIMEOUT": "0",
		}
		for key, value := range want {
			if got := q.Get(key); got != value {
				t.Errorf("%s = %q, want %q", key, got, value)
			}
		}
	})
}

func TestDriverDSNFromTheConfiguredFields(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		cfg      Config
		wantPort int
	}{
		"a zero port selects 1521": {
			cfg:      Config{Host: "db.example", Service: "FREEPDB1"},
			wantPort: 1521,
		},
		"an explicit port is kept": {
			cfg:      Config{Host: "db.example", Service: "FREEPDB1", Port: 15210},
			wantPort: 15210,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := driverDSN(tc.cfg, "")
			if err != nil {
				t.Fatalf("driverDSN() = %v, want a connection string", err)
			}

			parsed, err := oracledriver.ParseConfig(got)
			if err != nil {
				t.Fatalf("ParseConfig() = %v, want nil", err)
			}
			if parsed.Servers[0].Port != tc.wantPort {
				t.Errorf("Port = %d, want %d", parsed.Servers[0].Port, tc.wantPort)
			}
			if parsed.Servers[0].Addr != "db.example" {
				t.Errorf("Addr = %q, want %q", parsed.Servers[0].Addr, "db.example")
			}
			if parsed.ServiceName != "FREEPDB1" {
				t.Errorf("ServiceName = %q, want %q", parsed.ServiceName, "FREEPDB1")
			}
		})
	}
}

// A password is the field most likely to carry a character that would end the
// connection string early, so the escaping is asserted rather than assumed.
func TestDriverDSNSurvivesAnAwkwardPassword(t *testing.T) {
	t.Parallel()

	const password = "p@ss/w?rd&=#1"

	got, err := driverDSN(Config{
		Host: "db.example", Service: "FREEPDB1", User: "scott", Password: password,
	}, "")
	if err != nil {
		t.Fatalf("driverDSN() = %v, want a connection string", err)
	}

	parsed, err := oracledriver.ParseConfig(got)
	if err != nil {
		t.Fatalf("ParseConfig() = %v, want nil", err)
	}
	if parsed.UserID != "scott" {
		t.Errorf("UserID = %q, want %q", parsed.UserID, "scott")
	}
	if parsed.DatabaseInfo.Password != password {
		t.Errorf("Password = %q, want %q", parsed.DatabaseInfo.Password, password)
	}
}

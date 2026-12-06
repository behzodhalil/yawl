package backup

import (
	"strings"
	"testing"
)

const pgDumpallRoles = `--
-- PostgreSQL database cluster dump
--

\restrict Sjr0hEGicas15aBx3fziVcc5y5rLD5mMMZUrEsc1NYDgaQAeFSjoHfAWumDEafw

SET default_transaction_read_only = off;

SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;

--
-- Roles
--

CREATE ROLE "We""ird; Role";
ALTER ROLE "We""ird; Role" WITH NOSUPERUSER INHERIT NOCREATEROLE NOCREATEDB LOGIN NOREPLICATION NOBYPASSRLS PASSWORD 'SCRAM-SHA-256$4096:gu1O==$Edd=:QNA=';
CREATE ROLE app;
ALTER ROLE app WITH SUPERUSER INHERIT CREATEROLE CREATEDB LOGIN REPLICATION BYPASSRLS PASSWORD 'SCRAM-SHA-256$4096:hLA=$w31=:INs=';
CREATE ROLE postgres;
ALTER ROLE postgres WITH SUPERUSER INHERIT CREATEROLE CREATEDB LOGIN REPLICATION BYPASSRLS;
CREATE ROLE pg_custom;
CREATE ROLE backoffice_reader;
ALTER ROLE backoffice_reader WITH NOSUPERUSER INHERIT NOCREATEROLE NOCREATEDB NOLOGIN NOREPLICATION NOBYPASSRLS;
COMMENT ON ROLE backoffice_reader IS 'it''s
multi-line; with -- and \ inside';

--
-- User Config "backoffice_reader"
--

ALTER ROLE backoffice_reader SET search_path TO 'public';
ALTER ROLE app SET work_mem TO '64MB';

--
-- Role memberships
--

GRANT backoffice_reader TO "We""ird; Role" WITH INHERIT TRUE GRANTED BY app;
GRANT pg_read_all_data TO backoffice_reader WITH INHERIT TRUE GRANTED BY app;
GRANT backoffice_reader TO app WITH INHERIT TRUE GRANTED BY app;
GRANT postgres TO backoffice_reader WITH INHERIT TRUE GRANTED BY app;
GRANT app TO backoffice_reader WITH INHERIT TRUE GRANTED BY app;

\unrestrict Sjr0hEGicas15aBx3fziVcc5y5rLD5mMMZUrEsc1NYDgaQAeFSjoHfAWumDEafw

--
-- PostgreSQL database cluster dump complete
--
`

func TestFilterRolesKeepsOnlyTheAppsOwnRoles(t *testing.T) {
	got := string(filterRoles([]byte(pgDumpallRoles)))
	want := `CREATE ROLE "We""ird; Role";
ALTER ROLE "We""ird; Role" WITH NOSUPERUSER INHERIT NOCREATEROLE NOCREATEDB LOGIN NOREPLICATION NOBYPASSRLS PASSWORD 'SCRAM-SHA-256$4096:gu1O==$Edd=:QNA=';
CREATE ROLE backoffice_reader;
ALTER ROLE backoffice_reader WITH NOSUPERUSER INHERIT NOCREATEROLE NOCREATEDB NOLOGIN NOREPLICATION NOBYPASSRLS;
COMMENT ON ROLE backoffice_reader IS 'it''s
multi-line; with -- and \ inside';
ALTER ROLE backoffice_reader SET search_path TO 'public';
GRANT backoffice_reader TO "We""ird; Role" WITH INHERIT TRUE GRANTED BY app;
GRANT pg_read_all_data TO backoffice_reader WITH INHERIT TRUE GRANTED BY app;
GRANT app TO backoffice_reader WITH INHERIT TRUE GRANTED BY app;
`
	if got != want {
		t.Fatalf("filtered:\n%s\nwant:\n%s", got, want)
	}
}

func TestFilterRolesOfNothing(t *testing.T) {
	for _, in := range []string{"", "dump-bytes", "--\n-- PostgreSQL database cluster dump\n--\n\nSET client_encoding = 'UTF8';\nCREATE ROLE app;\n"} {
		if got := filterRoles([]byte(in)); len(got) != 0 {
			t.Fatalf("%q filtered to %q", in, got)
		}
	}
	if s, err := rolesScript(nil); err != nil || s != "" {
		t.Fatalf("%q %v", s, err)
	}
}

func TestRolesScriptCreatesOnlyMissingRolesAndTouchesNoOther(t *testing.T) {
	s, err := rolesScript(filterRoles([]byte(pgDumpallRoles)))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"DO $yawl_roles$\nDECLARE yawl_created text[] := '{}';\nBEGIN\n",
		`BEGIN CREATE ROLE backoffice_reader; yawl_created := yawl_created || 'backoffice_reader'::text; EXCEPTION WHEN duplicate_object THEN NULL; END;`,
		`BEGIN CREATE ROLE "We""ird; Role"; yawl_created := yawl_created || 'We"ird; Role'::text; EXCEPTION WHEN duplicate_object THEN NULL; END;`,
		`IF 'backoffice_reader' = ANY (yawl_created) THEN ALTER ROLE backoffice_reader WITH NOSUPERUSER`,
		`IF 'backoffice_reader' = ANY (yawl_created) THEN COMMENT ON ROLE backoffice_reader IS 'it''s` + "\n" + `multi-line; with -- and \ inside'; END IF;`,
		`IF 'We"ird; Role' = ANY (yawl_created) THEN GRANT backoffice_reader TO "We""ird; Role" WITH INHERIT TRUE GRANTED BY app; END IF;`,
		`IF 'backoffice_reader' = ANY (yawl_created) THEN GRANT pg_read_all_data TO backoffice_reader`,
		"END\n$yawl_roles$;\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "ROLE app") || strings.Contains(s, "TO app") || strings.Contains(s, "postgres") || strings.Contains(s, "pg_custom") {
		t.Fatalf("script touches a built-in role:\n%s", s)
	}
	if strings.Index(s, "CREATE ROLE backoffice_reader") > strings.Index(s, "ALTER ROLE backoffice_reader") {
		t.Fatalf("altered before created:\n%s", s)
	}
}

func TestRolesScriptRefusesItsOwnQuoteTag(t *testing.T) {
	if _, err := rolesScript([]byte("COMMENT ON ROLE x IS '$yawl_roles$';\nCREATE ROLE x;\n")); err == nil {
		t.Fatal("a comment holding the quote tag was wrapped")
	}
}

func TestRolesKey(t *testing.T) {
	if got := RolesKey("yawl/acme/production/db/20261206T030000Z-bak_1.dump.age"); got != "yawl/acme/production/db/20261206T030000Z-bak_1.dump.roles.age" {
		t.Fatal(got)
	}
	for key, want := range map[string]bool{"a/b.dump.age": true, "a/b.sql.age": false, "a/base/b.tar.age": false, "a/b.dump.roles.age": false} {
		if hasRoles(key) != want {
			t.Errorf("hasRoles(%q) = %v", key, !want)
		}
	}
}

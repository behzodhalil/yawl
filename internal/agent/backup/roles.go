package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"filippo.io/age"
	"github.com/minio/minio-go/v7"

	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/seal"
)

const (
	rolesQuoteTag  = "$yawl_roles$"
	rolesApplyExit = 97
	RolesFile      = "/tmp/yawl-roles.sql"
	ReadRoles      = "read -r roles_bytes\ndd bs=1 count=\"$roles_bytes\" status=none of=" + RolesFile + "\n"
	quietRoles     = "\\set VERBOSITY terse\n\\set SHOW_CONTEXT never\nSET log_min_messages = panic;\nSET log_min_error_statement = panic;\n"
)

var (
	errRolesApply = errors.New("roles apply failed")
	applyRoles    = "set -e\n" + ReadRoles + ApplyRolesWith("psql -U app -d app") + "exec \"$@\"\n"
)

func ApplyRolesWith(psql string) string {
	return psql + " -X -q -v ON_ERROR_STOP=1 -f " + RolesFile + " || exit " + strconv.Itoa(rolesApplyExit) + "\n"
}

func RolesKey(key string) string { return strings.TrimSuffix(key, ".age") + ".roles.age" }

func hasRoles(key string) bool { return strings.HasSuffix(key, ".dump.age") }

func builtinRole(name string) bool {
	return name == "app" || name == "postgres" || strings.HasPrefix(name, "pg_")
}

type roleStmt struct {
	sql, role, granted string
	create             bool
}

func splitStatements(s string) []string {
	var out []string
	var b strings.Builder
	single, double := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if b.Len() == 0 {
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				continue
			}
			if c == '\\' || strings.HasPrefix(s[i:], "--") {
				eol := strings.IndexByte(s[i:], '\n')
				if eol < 0 {
					break
				}
				i += eol
				continue
			}
		}
		b.WriteByte(c)
		switch {
		case c == '\'' && !double:
			single = !single
		case c == '"' && !single:
			double = !double
		case c == ';' && !single && !double:
			out = append(out, b.String())
			b.Reset()
		}
	}
	return out
}

func ident(s string) (name, rest string, ok bool) {
	if strings.HasPrefix(s, `"`) {
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			if s[i] != '"' {
				b.WriteByte(s[i])
				continue
			}
			if i+1 < len(s) && s[i+1] == '"' {
				b.WriteByte('"')
				i++
				continue
			}
			return b.String(), s[i+1:], true
		}
		return "", "", false
	}
	end := strings.IndexAny(s, " \t\r\n;")
	if end <= 0 {
		return "", "", false
	}
	return s[:end], s[end:], true
}

func parseRole(sql string) (roleStmt, bool) {
	for _, verb := range []string{"CREATE ROLE ", "ALTER ROLE ", "COMMENT ON ROLE "} {
		if rest, found := strings.CutPrefix(sql, verb); found {
			name, _, ok := ident(rest)
			return roleStmt{sql: sql, role: name, create: verb == "CREATE ROLE "}, ok
		}
	}
	rest, found := strings.CutPrefix(sql, "GRANT ")
	if !found {
		return roleStmt{}, false
	}
	granted, rest, ok := ident(rest)
	if rest, found = strings.CutPrefix(rest, " TO "); !ok || !found || granted == "app" || granted == "postgres" {
		return roleStmt{}, false
	}
	member, _, ok := ident(rest)
	return roleStmt{sql: sql, role: member, granted: granted}, ok
}

func ownRoles(dump []byte) []roleStmt {
	var out []roleStmt
	for _, sql := range splitStatements(string(dump)) {
		if s, ok := parseRole(sql); ok && !builtinRole(s.role) {
			out = append(out, s)
		}
	}
	return out
}

func filterRoles(dump []byte) []byte {
	var b bytes.Buffer
	for _, s := range ownRoles(dump) {
		b.WriteString(s.sql + "\n")
	}
	return b.Bytes()
}

func literal(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func rolesScript(roles []byte) (string, error) {
	stmts := ownRoles(roles)
	if len(stmts) == 0 {
		return "", nil
	}
	var b strings.Builder
	b.WriteString(quietRoles + "DO " + rolesQuoteTag + "\nDECLARE yawl_created text[] := '{}';\nBEGIN\n")
	for _, s := range stmts {
		if strings.Contains(s.sql, rolesQuoteTag) {
			return "", errors.New("the roles hold " + rolesQuoteTag + " and cannot be applied safely")
		}
		created := literal(s.role) + " = ANY (yawl_created)"
		if s.granted != "" && !strings.HasPrefix(s.granted, "pg_") {
			created += " AND " + literal(s.granted) + " = ANY (yawl_created)"
		}
		if s.create {
			fmt.Fprintf(&b, "BEGIN %s yawl_created := yawl_created || %s::text; EXCEPTION WHEN duplicate_object THEN NULL; END;\n", s.sql, literal(s.role))
		} else {
			fmt.Fprintf(&b, "IF %s THEN %s END IF;\n", created, s.sql)
		}
	}
	b.WriteString("END\n" + rolesQuoteTag + ";\n")
	return b.String(), nil
}

func rolesHead(script string) []byte { return []byte(strconv.Itoa(len(script)) + "\n" + script) }

func DumpRoles(ctx context.Context, rt runtime.Runtime, db DB, to seal.PublicKey, t Target, key string, extra ...age.Recipient) (string, error) {
	if !hasRoles(key) {
		return "", nil
	}
	spec := runtime.ContainerSpec{Image: db.Image, Network: db.Network, Env: []string{"PGPASSWORD=" + db.Password},
		Cmd: []string{"pg_dumpall", "--roles-only", "-h", db.Host, "-U", "app", "-l", "app"}}
	var out, sealed bytes.Buffer
	exit, stderr, err := rt.RunOnce(ctx, spec, nil, &out)
	if err == nil && exit != 0 {
		err = fmt.Errorf("pg_dumpall exited %d: %s", exit, stderr)
	}
	if err != nil {
		return "", err
	}
	enc, err := encrypter(&sealed, to, extra...)
	if err != nil {
		return "", err
	}
	if _, err := enc.Write(filterRoles(out.Bytes())); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	c, err := t.client()
	if err != nil {
		return "", err
	}
	if _, err := c.PutObject(ctx, t.Bucket, RolesKey(key), bytes.NewReader(sealed.Bytes()), int64(sealed.Len()),
		minio.PutObjectOptions{ContentType: "application/octet-stream"}); err != nil {
		return "", fmt.Errorf("upload to %s: %w", t.Bucket, err)
	}
	sum := sha256.Sum256(sealed.Bytes())
	return hex.EncodeToString(sum[:]), nil
}

func rolesFrom(ctx context.Context, t Target, key, sum string, id *age.X25519Identity, words wording) (string, error) {
	if sum == "" {
		return "", nil
	}
	c, err := t.client()
	if err != nil {
		return "", err
	}
	rk := RolesKey(key)
	obj, err := c.GetObject(ctx, t.Bucket, rk, minio.GetObjectOptions{})
	if err != nil {
		return "", fmt.Errorf("fetch %s: %w", rk, err)
	}
	defer obj.Close()
	f, err := verified(obj, sum, words.aborted)
	if err != nil {
		return "", fmt.Errorf("%s: %w", rk, err)
	}
	defer f.Close()
	plain, err := age.Decrypt(f, id)
	if err != nil {
		return "", fmt.Errorf("%s: %s: %w", rk, words.decrypt, err)
	}
	roles, err := io.ReadAll(plain)
	if err != nil {
		return "", fmt.Errorf("%s: %w", rk, err)
	}
	script, err := rolesScript(roles)
	if err != nil {
		return "", fmt.Errorf("%s: %w%s", rk, err, words.aborted)
	}
	return script, nil
}

func rolesRestoreSpec(db DB) runtime.ContainerSpec {
	s := restoreSpec(db)
	s.Env = append(s.Env, "PGHOST="+db.Host)
	s.Cmd = append([]string{"sh", "-c", applyRoles, "sh"}, s.Cmd...)
	return s
}

package contract_test

import (
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/contract"
)

// theCases are the cases docs/decisions/secrets.md §7 lists, every one: a
// case taken out of the data fails here, and one added is added here too.
var theCases = []string{
	"gated.attached", "gated.other_host", "gated.plain_http", "gated.redirect_kept", "gated.redirect_other", "gated.redirect_same",
	"gated.host_header", "gated.address_literal", "gated.port", "gated.case_and_dot", "gated.suffix", "gated.user_part",
	"gated.replaces", "gated.http2", "gated.websocket", "gated.private", "gated.not_set", "gated.other_workspace", "gated.deleted",
}

// placeholder is a name the cases' command lines and expectations stand in
// for: a role's host, the role's host in capitals, the run, the secret.
var placeholder = regexp.MustCompile(`\$[A-Za-z_][A-Za-z0-9_]*`)

// The cases of an attach (§8, §11) hold to themselves: each id once, in the
// design's list; every role, rule, need, header and `why` one the contract
// knows; every step a command and at least one outcome; every placeholder
// one a runner is told how to fill.
func TestTheCasesOfAnAttachHoldToThemselves(t *testing.T) {
	cases := contract.AttachCases()
	var ids []string
	for _, c := range cases {
		ids = append(ids, c.ID)
	}
	assert.Equal(t, theCases, ids, "the design's cases, in its order, each once")

	assert.Equal(t, []string{"gated", "other", "unset", "sub_apex", "sub_child", "sub_lookalike", "second_zone_lookalike", "private", "gated_8443", "address"},
		contract.Roles(), "the roles of the map of names a runner is given")
	assert.Equal(t, []string{"host_not_allowed", "address_not_reached", "not_a_port", "rate", "secret_not_set", "secret_unavailable",
		"secret_needs_https", "secret_host_mismatch", "not_delivered"}, contract.Whys(), "the closed list of `why`")
	rules := contract.AttachRules()
	require.Len(t, rules, 10, "the ten rules of an attach")
	for n := 1; n <= 10; n++ {
		assert.NotEmpty(t, rules[n], "rule %d", n)
	}

	roles, whys, needs := contract.Roles(), contract.Whys(), contract.AttachNeeds()
	known := map[string]bool{"$RUN": true, "$NAME": true, "$GATED": true}
	for _, r := range roles {
		known["$"+r] = true
	}
	covered := map[int]bool{}
	for _, c := range cases {
		assert.True(t, strings.HasPrefix(c.ID, contract.WayGated+"."), "%s: the cases are of the gated way", c.ID)
		require.NotEmpty(t, c.Covers, c.ID)
		assert.True(t, slices.IsSorted(c.Covers), "%s: the rules it covers, in order", c.ID)
		for _, n := range c.Covers {
			assert.Contains(t, rules, n, "%s covers rule %d, which is none of the ten", c.ID, n)
			covered[n] = true
		}
		require.NotEmpty(t, c.Steps, c.ID)
		for i, s := range c.Steps {
			at := c.ID + " step " + strconv.Itoa(i+1)
			require.NotEmpty(t, s.Roles, at)
			for _, r := range s.Roles {
				assert.Contains(t, roles, r, "%s needs the role %s, which is no role", at, r)
			}
			for _, n := range s.Needs {
				assert.Contains(t, needs, n, "%s needs %s, which is nothing a runner is told of", at, n)
			}
			assert.True(t, strings.HasPrefix(s.Send, "curl "), "%s: a request needs curl alone", at)
			assert.Contains(t, s.Send, "/w/$RUN/", "%s: the request is one the witness keeps", at)
			for _, p := range placeholder.FindAllString(s.Send, -1) {
				assert.True(t, known[p], "%s: %s stands for nothing a runner fills", at, p)
			}
			usesRole := false
			for _, r := range s.Roles {
				usesRole = usesRole || strings.Contains(s.Send, "$"+r) || (r == contract.RoleGated && strings.Contains(s.Send, "$GATED"))
			}
			assert.True(t, usesRole, "%s: the request names none of the roles it needs", at)
			require.NotEmpty(t, s.Expect, at)
			for _, o := range s.Expect {
				if o.Status != "" {
					assert.Regexp(t, `^[1-5][0-9][0-9]$`, o.Status, at)
				}
				if o.Refusal != "" {
					assert.Contains(t, contract.Codes(), o.Refusal, "%s: the refusal a command sees has a code of the contract", at)
				}
				require.NotEmpty(t, o.Witness, "%s: what the witness saw is said", at)
				for role, a := range o.Witness {
					assert.Contains(t, s.Roles, role, "%s: the witness is asked about %s, a role the step does not need", at, role)
					assert.Contains(t, []string{contract.HeaderPresent, contract.HeaderAbsent, contract.HeaderNone}, a.Header, at)
					assert.Equal(t, a.Header == contract.HeaderNone, a.Count == 0, "%s: nothing arrived exactly where the header is none", at)
				}
				for _, l := range o.Lines {
					// the refusal a command sees, by the line's why (§8.3)
					switch l.Why {
					case contract.WhySecretNeedsHTTPS, contract.WhySecretHostMismatch, contract.WhyAddressNotReached, contract.WhyHostNotAllowed:
						assert.Equal(t, contract.CodeForbiddenEgress, o.Refusal, "%s: refused by the party's rule (%s)", at, l.Why)
						assert.Equal(t, "403", o.Status, at)
					case contract.WhySecretNotSet:
						assert.Equal(t, contract.CodeNeedsCredential, o.Refusal, at)
						assert.Equal(t, "403", o.Status, at)
					}
					if l.Why != "" {
						assert.Contains(t, whys, l.Why, "%s: %s is not in the closed list of `why`", at, l.Why)
					}
					assert.False(t, l.Allowed && l.Why != "" && l.Why != contract.WhyNotDelivered, "%s: an allowed line says why only where it was not delivered", at)
					assert.False(t, !l.Allowed && l.Why == "", "%s: a refused line says why", at)
					assert.False(t, len(l.Secrets) > 0 && l.SecretRefused != "", "%s: a line attached a secret or refused one, not both", at)
					assert.NotContains(t, l.Path, "?", "%s: a line's path holds no query", at)
					for _, p := range placeholder.FindAllString(l.Host+l.Path+l.Destination+strings.Join(l.Secrets, " ")+l.SecretRefused, -1) {
						assert.True(t, known[p] || p == contract.AnyName, "%s: %s stands for nothing a runner fills", at, p)
					}
				}
			}
		}
	}
	for n := range rules {
		if n != 10 {
			assert.True(t, covered[n], "rule %d is covered by no case", n)
		}
	}
	assert.True(t, covered[10], "rule 10 is held in every case, and named by one")
}

// The table of cases in docs/workspace-1.md §11 is the data's: every case
// is a row, with the rules it covers and the roles it needs, and every row
// is a case.
func TestTheContractsTableOfCasesIsTheData(t *testing.T) {
	doc, err := os.ReadFile("../docs/workspace-1.md")
	require.NoError(t, err)
	row := regexp.MustCompile("^\\| `(gated\\.[a-z0-9_]+)` \\| ([^|]*) \\| ([^|]*) \\|")
	rows := map[string][2]string{}
	var order []string
	for _, line := range strings.Split(string(doc), "\n") {
		if m := row.FindStringSubmatch(line); m != nil {
			_, twice := rows[m[1]]
			assert.False(t, twice, "%s is a row twice", m[1])
			rows[m[1]] = [2]string{strings.TrimSpace(m[2]), strings.TrimSpace(m[3])}
			order = append(order, m[1])
		}
	}
	var ids []string
	for _, c := range contract.AttachCases() {
		ids = append(ids, c.ID)
		r, ok := rows[c.ID]
		if !assert.True(t, ok, "%s is a case and no row of the table", c.ID) {
			continue
		}
		var covers []string
		for _, n := range c.Covers {
			covers = append(covers, strconv.Itoa(n))
		}
		assert.Equal(t, strings.Join(covers, ", "), r[0], "%s: the rules it covers", c.ID)
		var roles []string
		for _, s := range c.Steps {
			for _, role := range s.Roles {
				if !slices.Contains(roles, role) {
					roles = append(roles, role)
				}
			}
		}
		assert.Equal(t, "`"+strings.Join(roles, "`, `")+"`", r[1], "%s: the roles it needs", c.ID)
	}
	assert.Equal(t, ids, order, "the table's rows are the cases, in the data's order")
}

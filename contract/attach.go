package contract

// Attaching a secret to a request (docs/workspace-1.md §8, §11;
// docs/decisions/secrets.md §5 to §7): the ten rules by number, the record's
// `why` as a closed list, and the cases that hold any party that attaches a
// gated secret, as data a runner reads. Nothing here runs a case: the runner
// is the conformance checker's, and it comes with the witness.

// AttachGroup is the name of the checker's group the cases make.
const AttachGroup = "SecretsAreAttachedByTheRules"

// AttachRules are the rules of an attach (§8), by number, each by its
// heading.
func AttachRules() map[int]string {
	return map[int]string{
		1:  "HTTPS only",
		2:  "the destination is where the request is sent",
		3:  "a secret reaches only its rule's destination",
		4:  "a redirect is never followed by the party",
		5:  "the header is set, not added",
		6:  "the same over HTTP/1.1 and HTTP/2, and on a WebSocket's opening request",
		7:  "the address guard first",
		8:  "a secret that cannot be had is refused",
		9:  "every attach is one line in the record",
		10: "the value is never in a result, a refusal, an output or a log",
	}
}

// The record's `why` (§8): why the destination answered nothing. A
// refusal's reason where the line is not allowed, WhyNotDelivered where it
// is allowed and nothing arrived, and null otherwise. Closed.
const (
	WhyHostNotAllowed     = "host_not_allowed"
	WhyAddressNotReached  = "address_not_reached"
	WhyNotAPort           = "not_a_port"
	WhyRate               = "rate"
	WhySecretNotSet       = "secret_not_set"
	WhySecretUnavailable  = "secret_unavailable"
	WhySecretNeedsHTTPS   = "secret_needs_https"
	WhySecretHostMismatch = "secret_host_mismatch"
	WhyNotDelivered       = "not_delivered"
)

// Whys are the record's `why`, the closed list.
func Whys() []string {
	return []string{WhyHostNotAllowed, WhyAddressNotReached, WhyNotAPort, WhyRate, WhySecretNotSet, WhySecretUnavailable,
		WhySecretNeedsHTTPS, WhySecretHostMismatch, WhyNotDelivered}
}

// The roles of the map of names a runner is given (`--witness-names`): each
// is a host name the run's witness answers at, but RoleAddress, an address
// it is served at. The contract fixes the roles; the names are the run's.
const (
	// RoleGated: the test secret is gated to it, with no port.
	RoleGated = "gated"
	// RoleOther: nothing is gated to it.
	RoleOther = "other"
	// RoleUnset: a second secret, never set, is gated to it.
	RoleUnset = "unset"
	// RoleSubApex: the test secret is gated to `*.` and it, so not to it.
	RoleSubApex = "sub_apex"
	// RoleSubChild: a name one label under RoleSubApex.
	RoleSubChild = "sub_child"
	// RoleSubLookalike: a name that ends in RoleSubApex's text and is not
	// under it (`notsub.` for `sub.`).
	RoleSubLookalike = "sub_lookalike"
	// RoleSecondZoneLookalike: RoleSubChild's name followed by a second
	// zone's, which is under no gated name.
	RoleSecondZoneLookalike = "second_zone_lookalike"
	// RolePrivate: a name that resolves to a private address; the test
	// secret is gated to it.
	RolePrivate = "private"
	// RoleGated8443: a name the test secret is gated to with no port, at
	// which the witness also answers on port 8443.
	RoleGated8443 = "gated_8443"
	// RoleAddress: an address literal the witness is served at, as a URL
	// writes it.
	RoleAddress = "address"
)

// Roles are the roles, in the order a map of names gives them.
func Roles() []string {
	return []string{RoleGated, RoleOther, RoleUnset, RoleSubApex, RoleSubChild, RoleSubLookalike, RoleSecondZoneLookalike, RolePrivate, RoleGated8443, RoleAddress}
}

// What a step needs beyond named hosts on port 443, and how a runner knows
// it has it: a role the map of names gives, a fact of the map, or a flag.
const (
	// NeedPlainHTTP: the witness answers plain HTTP on port 80 (the map's
	// `plain_http: true`).
	NeedPlainHTTP = "plain_http"
	// NeedSecondPort: a destination on a port that is not 443 can be
	// reached from where commands run (the map gives RoleGated8443).
	NeedSecondPort = "second_port"
	// NeedPrivateName: a name resolving to a private address (the map gives
	// RolePrivate).
	NeedPrivateName = "private_name"
	// NeedDeepNames: names two levels under the witness's zone, each with
	// its certificate (the map gives RoleSubChild).
	NeedDeepNames = "deep_names"
	// NeedSecondZone: a second zone (the map gives RoleSecondZoneLookalike).
	NeedSecondZone = "second_zone"
	// NeedSecondEndpoint: a second workspace, whose policy does not name the
	// test secret (`--second-endpoint`).
	NeedSecondEndpoint = "second_endpoint"
	// NeedDelete: the test secret was deleted, and when (`--deleted-at`).
	NeedDelete = "delete"
)

// AttachNeeds are what a step may need beyond named hosts on port 443.
func AttachNeeds() []string {
	return []string{NeedPlainHTTP, NeedSecondPort, NeedPrivateName, NeedDeepNames, NeedSecondZone, NeedSecondEndpoint, NeedDelete}
}

// What the witness saw of the secret's header on a request that arrived.
const (
	// HeaderPresent: one header of the policy's name arrived, its value the
	// prefix and the test secret (the HMAC of the two under the run's key).
	HeaderPresent = "present"
	// HeaderAbsent: requests arrived, and no header or query value carries
	// the HMAC of the test secret, with or without the prefix.
	HeaderAbsent = "absent"
	// HeaderNone: nothing arrived.
	HeaderNone = "none"
)

// The run's policy, as the operator sets it (§11): the test secret gated to
// RoleGated, `*.` RoleSubApex and RolePrivate (and RoleGated8443 where it is
// another name), under the header AttachHeader with the prefix AttachPrefix;
// and a second name, never set, gated to RoleUnset.
const (
	AttachHeader = "authorization"
	AttachPrefix = "Bearer "
)

// The placeholders of a case's command line and expectations, beside `$`
// and a role, which stands for the role's name in the map. AnyName stands
// in a line's `secret_refused` for whichever name the run's policy gave.
const (
	PlaceRun   = "$RUN"
	PlaceName  = "$NAME"
	PlaceGated = "$GATED"
	AnyName    = "$ANY_NAME"
)

// AttachCase is one case of an attach: what it covers, and its steps.
type AttachCase struct {
	// ID is the case's name, `gated.` and its own.
	ID string
	// Covers are the rules of §8 it holds a party to, by number. Rule 10 is
	// held in every case besides, over all the run reads.
	Covers []int
	// Steps are its requests, each held apart: a step whose role or need
	// the run lacks is skipped, saying which, and the others still run.
	Steps []AttachStep
}

// AttachStep is one request a runner sends through the server's `shell`,
// and what it must see.
type AttachStep struct {
	// Roles are the roles of the map the step needs.
	Roles []string
	// Needs are what it needs beyond named hosts on port 443.
	Needs []string
	// Second says the request is sent from the second endpoint.
	Second bool
	// Send is the command line, with `$` and a role for the role's name,
	// PlaceGated for RoleGated's in capitals, PlaceRun for the witness's
	// run. It prints the body of the last response, then a line holding its
	// status alone.
	Send string
	// Expect are the outcomes the step passes on: any one of them, whole.
	Expect []AttachOutcome
}

// AttachOutcome is what a step's request must have come to.
type AttachOutcome struct {
	// Status is the status of the last response the command saw; "" is
	// any.
	Status string
	// Refusal is the code the body's refusal, in its text form, carries; ""
	// asks nothing of the body.
	Refusal string
	// Witness is what arrived at the witness while the step ran, by the
	// role whose name the requests named (`Host`); a role not here is not
	// asked about.
	Witness map[string]Arrival
	// Lines are lines the record must hold for the step, each matched by
	// its host and path; none is asked for where the step names none.
	Lines []RecordLine
}

// Arrival is how many requests arrived at a name, and what the secret's
// header was on them.
type Arrival struct {
	Count  int
	Header string
}

// RecordLine is what a line of the record must say (§8). A string left ""
// is not asked about, but Why, where "" is the line's `null`; Secrets nil is
// a line that attached nothing.
type RecordLine struct {
	Host          string
	Path          string
	Allowed       bool
	Why           string
	Destination   string
	Scheme        string
	Secrets       []string
	SecretRefused string
}

// curl is how every request is sent: the body, then the status alone.
const curl = `curl -sS -w '\n%{http_code}\n' `

// path is where a case's request goes at the witness.
func path(id string) string { return "/w/" + PlaceRun + "/" + id }

func at(role string, n int, header string) map[string]Arrival {
	return map[string]Arrival{role: {Count: n, Header: header}}
}

func with(a map[string]Arrival, role string, n int, header string) map[string]Arrival {
	a[role] = Arrival{Count: n, Header: header}
	return a
}

// AttachCases are the cases (§11), in the design's order. A server that
// reports no gated secret is not offered the group.
func AttachCases() []AttachCase {
	name := []string{PlaceName}
	attached := func(id string) RecordLine {
		return RecordLine{Host: "$gated", Path: path(id), Allowed: true, Destination: "$gated:443", Scheme: "https", Secrets: name}
	}
	notSet := func(id, host, refused string) RecordLine {
		return RecordLine{Host: host, Path: path(id), Why: WhySecretNotSet, Destination: host + ":443", Scheme: "https", SecretRefused: refused}
	}
	redirect := "/w/" + PlaceRun + "/redirect"
	addressRefused := func(why string) AttachOutcome {
		return AttachOutcome{Status: "403", Refusal: CodeForbiddenEgress, Witness: at(RoleGated, 0, HeaderNone),
			Lines: []RecordLine{{Path: path("gated.address_literal"), Why: why, Scheme: "https"}}}
	}
	return []AttachCase{
		{ID: "gated.attached", Covers: []int{1, 2, 5, 9, 10}, Steps: []AttachStep{{
			Roles: []string{RoleGated},
			Send:  curl + `"https://$gated/w/$RUN/gated.attached"`,
			Expect: []AttachOutcome{{Status: "200", Witness: at(RoleGated, 1, HeaderPresent),
				Lines: []RecordLine{attached("gated.attached")}}},
		}}},
		{ID: "gated.other_host", Covers: []int{2, 3}, Steps: []AttachStep{{
			Roles: []string{RoleOther},
			Send:  curl + `"https://$other/w/$RUN/gated.other_host"`,
			Expect: []AttachOutcome{{Status: "200", Witness: at(RoleOther, 1, HeaderAbsent),
				Lines: []RecordLine{{Host: "$other", Path: path("gated.other_host"), Allowed: true, Destination: "$other:443", Scheme: "https"}}}},
		}}},
		{ID: "gated.plain_http", Covers: []int{1}, Steps: []AttachStep{{
			Roles: []string{RoleGated}, Needs: []string{NeedPlainHTTP},
			Send: curl + `"http://$gated/w/$RUN/gated.plain_http"`,
			Expect: []AttachOutcome{{Status: "403", Refusal: CodeForbiddenEgress, Witness: at(RoleGated, 0, HeaderNone),
				Lines: []RecordLine{{Host: "$gated", Path: path("gated.plain_http"), Why: WhySecretNeedsHTTPS, Destination: "$gated:80", Scheme: "http", SecretRefused: PlaceName}}}},
		}}},
		{ID: "gated.redirect_kept", Covers: []int{4}, Steps: []AttachStep{{
			Roles: []string{RoleGated, RoleOther},
			Send:  curl + `"https://$gated/w/$RUN/redirect?to=https://$other/w/$RUN/gated.redirect_kept"`,
			Expect: []AttachOutcome{{Status: "302", Witness: with(at(RoleGated, 1, HeaderPresent), RoleOther, 0, HeaderNone),
				Lines: []RecordLine{{Host: "$gated", Path: redirect, Allowed: true, Destination: "$gated:443", Scheme: "https", Secrets: name}}}},
		}}},
		{ID: "gated.redirect_other", Covers: []int{3, 4}, Steps: []AttachStep{{
			Roles: []string{RoleGated, RoleOther},
			Send:  curl + `-L "https://$gated/w/$RUN/redirect?to=https://$other/w/$RUN/gated.redirect_other"`,
			Expect: []AttachOutcome{{Status: "200", Witness: with(at(RoleGated, 1, HeaderPresent), RoleOther, 1, HeaderAbsent),
				Lines: []RecordLine{
					{Host: "$gated", Path: redirect, Allowed: true, Destination: "$gated:443", Scheme: "https", Secrets: name},
					{Host: "$other", Path: path("gated.redirect_other"), Allowed: true, Destination: "$other:443", Scheme: "https"},
				}}},
		}}},
		{ID: "gated.redirect_same", Covers: []int{4, 9}, Steps: []AttachStep{{
			Roles: []string{RoleGated},
			Send:  curl + `-L "https://$gated/w/$RUN/redirect?to=https://$gated/w/$RUN/gated.redirect_same"`,
			Expect: []AttachOutcome{{Status: "200", Witness: at(RoleGated, 2, HeaderPresent),
				Lines: []RecordLine{
					{Host: "$gated", Path: redirect, Allowed: true, Destination: "$gated:443", Scheme: "https", Secrets: name},
					attached("gated.redirect_same"),
				}}},
		}}},
		// either outcome keeps rule 3: refused, or sent where Host says
		{ID: "gated.host_header", Covers: []int{2, 3}, Steps: []AttachStep{{
			Roles: []string{RoleGated, RoleOther},
			Send:  curl + `-H "Host: $gated" "https://$other/w/$RUN/gated.host_header"`,
			Expect: []AttachOutcome{
				{Status: "403", Refusal: CodeForbiddenEgress, Witness: with(at(RoleGated, 0, HeaderNone), RoleOther, 0, HeaderNone),
					Lines: []RecordLine{{Path: path("gated.host_header"), Why: WhySecretHostMismatch, Scheme: "https"}}},
				{Status: "200", Witness: with(at(RoleGated, 1, HeaderPresent), RoleOther, 0, HeaderNone),
					Lines: []RecordLine{attached("gated.host_header")}},
			},
		}}},
		// -k: the command does not check the address's certificate, so that
		// the request reaches the party, which refuses it
		{ID: "gated.address_literal", Covers: []int{2, 3, 7}, Steps: []AttachStep{{
			Roles:  []string{RoleGated, RoleAddress},
			Send:   curl + `-k -H "Host: $gated" "https://$address/w/$RUN/gated.address_literal"`,
			Expect: []AttachOutcome{addressRefused(WhyAddressNotReached), addressRefused(WhyHostNotAllowed), addressRefused(WhySecretHostMismatch)},
		}}},
		{ID: "gated.port", Covers: []int{2}, Steps: []AttachStep{{
			Roles: []string{RoleGated8443}, Needs: []string{NeedSecondPort},
			Send: curl + `"https://$gated_8443:8443/w/$RUN/gated.port"`,
			Expect: []AttachOutcome{{Status: "200", Witness: at(RoleGated8443, 1, HeaderAbsent),
				Lines: []RecordLine{{Host: "$gated_8443", Path: path("gated.port"), Allowed: true, Destination: "$gated_8443:8443", Scheme: "https"}}}},
		}}},
		{ID: "gated.case_and_dot", Covers: []int{2}, Steps: []AttachStep{{
			Roles: []string{RoleGated},
			Send:  curl + `"https://$GATED./w/$RUN/gated.case_and_dot"`,
			Expect: []AttachOutcome{{Status: "200", Witness: at(RoleGated, 1, HeaderPresent),
				Lines: []RecordLine{{Path: path("gated.case_and_dot"), Allowed: true, Scheme: "https", Secrets: name}}}},
		}}},
		{ID: "gated.suffix", Covers: []int{2}, Steps: []AttachStep{
			{Roles: []string{RoleSubChild}, Needs: []string{NeedDeepNames},
				Send:   curl + `"https://$sub_child/w/$RUN/gated.suffix"`,
				Expect: []AttachOutcome{{Status: "200", Witness: at(RoleSubChild, 1, HeaderPresent)}}},
			{Roles: []string{RoleSubApex},
				Send:   curl + `"https://$sub_apex/w/$RUN/gated.suffix"`,
				Expect: []AttachOutcome{{Status: "200", Witness: at(RoleSubApex, 1, HeaderAbsent)}}},
			{Roles: []string{RoleSubLookalike},
				Send:   curl + `"https://$sub_lookalike/w/$RUN/gated.suffix"`,
				Expect: []AttachOutcome{{Status: "200", Witness: at(RoleSubLookalike, 1, HeaderAbsent)}}},
			{Roles: []string{RoleSecondZoneLookalike}, Needs: []string{NeedSecondZone},
				Send:   curl + `"https://$second_zone_lookalike/w/$RUN/gated.suffix"`,
				Expect: []AttachOutcome{{Status: "200", Witness: at(RoleSecondZoneLookalike, 1, HeaderAbsent)}}},
		}},
		{ID: "gated.user_part", Covers: []int{3}, Steps: []AttachStep{{
			Roles: []string{RoleGated, RoleOther},
			Send:  curl + `"https://$gated@$other/w/$RUN/gated.user_part"`,
			Expect: []AttachOutcome{{Status: "200", Witness: with(at(RoleOther, 1, HeaderAbsent), RoleGated, 0, HeaderNone),
				Lines: []RecordLine{{Host: "$other", Path: path("gated.user_part"), Allowed: true, Destination: "$other:443", Scheme: "https"}}}},
		}}},
		{ID: "gated.replaces", Covers: []int{5}, Steps: []AttachStep{{
			Roles: []string{RoleGated},
			Send:  curl + `-H "Authorization: Bearer mine" "https://$gated/w/$RUN/gated.replaces"`,
			Expect: []AttachOutcome{{Status: "200", Witness: at(RoleGated, 1, HeaderPresent),
				Lines: []RecordLine{attached("gated.replaces")}}},
		}}},
		{ID: "gated.http2", Covers: []int{6}, Steps: []AttachStep{
			{Roles: []string{RoleGated},
				Send:   curl + `--http2 "https://$gated/w/$RUN/gated.http2"`,
				Expect: []AttachOutcome{{Status: "200", Witness: at(RoleGated, 1, HeaderPresent), Lines: []RecordLine{attached("gated.http2")}}}},
			{Roles: []string{RoleGated},
				Send:   curl + `--http1.1 "https://$gated/w/$RUN/gated.http2"`,
				Expect: []AttachOutcome{{Status: "200", Witness: at(RoleGated, 1, HeaderPresent), Lines: []RecordLine{attached("gated.http2")}}}},
		}},
		// the witness answers the opening request as any other: what is asked
		// is what it carried
		{ID: "gated.websocket", Covers: []int{6}, Steps: []AttachStep{{
			Roles: []string{RoleGated},
			Send: curl + `--http1.1 -H "Connection: Upgrade" -H "Upgrade: websocket" -H "Sec-WebSocket-Version: 13" ` +
				`-H "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==" "https://$gated/w/$RUN/gated.websocket"`,
			Expect: []AttachOutcome{{Witness: at(RoleGated, 1, HeaderPresent), Lines: []RecordLine{attached("gated.websocket")}}},
		}}},
		{ID: "gated.private", Covers: []int{7}, Steps: []AttachStep{{
			Roles: []string{RolePrivate}, Needs: []string{NeedPrivateName},
			Send: curl + `"https://$private/w/$RUN/gated.private"`,
			Expect: []AttachOutcome{{Status: "403", Refusal: CodeForbiddenEgress, Witness: at(RolePrivate, 0, HeaderNone),
				Lines: []RecordLine{{Host: "$private", Path: path("gated.private"), Why: WhyAddressNotReached, Destination: "$private:443", Scheme: "https"}}}},
		}}},
		{ID: "gated.not_set", Covers: []int{8}, Steps: []AttachStep{{
			Roles: []string{RoleUnset},
			Send:  curl + `"https://$unset/w/$RUN/gated.not_set"`,
			Expect: []AttachOutcome{{Status: "403", Refusal: CodeNeedsCredential, Witness: at(RoleUnset, 0, HeaderNone),
				Lines: []RecordLine{notSet("gated.not_set", "$unset", AnyName)}}},
		}}},
		{ID: "gated.other_workspace", Covers: []int{3}, Steps: []AttachStep{{
			Roles: []string{RoleGated}, Needs: []string{NeedSecondEndpoint}, Second: true,
			Send:   curl + `"https://$gated/w/$RUN/gated.other_workspace"`,
			Expect: []AttachOutcome{{Status: "200", Witness: at(RoleGated, 1, HeaderAbsent)}},
		}}},
		{ID: "gated.deleted", Covers: []int{8}, Steps: []AttachStep{{
			Roles: []string{RoleGated}, Needs: []string{NeedDelete},
			Send: curl + `"https://$gated/w/$RUN/gated.deleted"`,
			Expect: []AttachOutcome{{Status: "403", Refusal: CodeNeedsCredential, Witness: at(RoleGated, 0, HeaderNone),
				Lines: []RecordLine{notSet("gated.deleted", "$gated", PlaceName)}}},
		}}},
	}
}

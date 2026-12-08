// Unit tests for scripts/diagnostics_mutate.mjs. They drive the exported
// analysis functions directly with the testdata/diagnostics/mutate fixtures
// and a stubbed git ancestry resolver, so no repository is needed, and then
// run the wired-up `diagnostics.mjs mutate` mode end to end.

import { test } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";
import { readFileSync } from "node:fs";

import {
	analyze,
	bashTransferRows,
	callFailed,
	collectSamples,
	groupMessages,
	groupMessagesExact,
	groupMessagesLegacy,
	opMixReport,
	taxonomyBucket,
	taxonomyRows,
	windowMetrics,
} from "./diagnostics_mutate.mjs";

const __dirname = dirname(fileURLToPath(import.meta.url));
const SCRIPT = join(__dirname, "diagnostics.mjs");
const FIXTURES = join(__dirname, "..", "testdata", "diagnostics", "mutate");
const OPS_FIXTURES = join(__dirname, "..", "testdata", "diagnostics", "ops");

function readJsonl(path) {
	return readFileSync(path, "utf8")
		.split("\n")
		.filter(Boolean)
		.map((line) => JSON.parse(line));
}

const toolRecords = readJsonl(join(FIXTURES, "tool.jsonl"));
const providerRecords = readJsonl(join(FIXTURES, "provider.jsonl"));
const forRun = (records, runID) => records.filter((r) => r.run_id === runID);

// --------------------------------------------------------------- grouping

test("exact grouping separates interleaved agents and a turn reset", () => {
	const messages = groupMessagesExact(forRun(toolRecords, "run-attr"), providerRecords);
	const count = (source, agentID, turn) =>
		messages.filter((m) => m.source === source && m.agentID === agentID && m.turn === turn).length;

	// parent t1, child-1 t1, child-2 t1, child-1 t2, parent t2, parent t3,
	// parent t1 (after /clear), parent t2.
	assert.equal(messages.length, 8);
	assert.equal(count("parent", "", 1), 2);
	assert.equal(count("parent", "", 2), 2);
	assert.equal(count("parent", "", 3), 1);
	assert.equal(count("sub_agent", "child-1", 1), 1);
	assert.equal(count("sub_agent", "child-1", 2), 1);
	assert.equal(count("sub_agent", "child-2", 1), 1);
	// The two parent turn-1 messages are the pre-reset and post-/clear ones,
	// not a merge: their call counts differ (3 before, 1 after).
	const parentT1 = messages.filter((m) => m.source === "parent" && m.turn === 1);
	assert.deepEqual(parentT1.map((m) => m.calls.length).sort(), [1, 3]);
});

test("exact grouping keeps several mutate calls in one message", () => {
	const messages = groupMessagesExact(forRun(toolRecords, "run-attr"), providerRecords);
	const first = messages.find((m) => m.source === "parent" && m.turn === 1 && m.calls.length === 3);
	assert.ok(first, "parent turn 1 should hold three mutate calls");
});

test("legacy grouping merges a pre-attribution run into one message", () => {
	const messages = groupMessagesLegacy(forRun(toolRecords, "run-legacy"), providerRecords);
	assert.equal(messages.length, 1);
	assert.equal(messages[0].calls.length, 2);
	assert.equal(messages[0].grouping, "legacy");
	// No payload.model on the records, so attribution falls back to the run's
	// most recent provider record.
	assert.equal(messages[0].model, "gpt-5.6-terra");
});

test("groupMessages picks the rule per run", () => {
	const legacy = groupMessages(forRun(toolRecords, "run-legacy"), providerRecords);
	assert.deepEqual(legacy.map((m) => m.grouping), ["legacy"]);
	const exact = groupMessages(forRun(toolRecords, "run-attr"), providerRecords);
	assert.ok(exact.every((m) => m.grouping === "exact"));
});

// ---------------------------------------------------------------- metrics

const call = (opsTotal, opsFailed, failures, outcome) => ({
	kind: "tool",
	run_id: "r",
	seq: 1,
	source: "parent",
	turn: 1,
	payload: { tool: "mutate", outcome: outcome ?? (opsFailed > 0 ? "error" : "ok"), ops_total: opsTotal, ops_failed: opsFailed, failures: failures ?? [] },
});

const message = (calls) => ({ runID: "r", source: "parent", agentID: "", agentType: "code", turn: 1, model: "m", grouping: "exact", calls });

test("per-call reason count divides by calls; raw count stays secondary", () => {
	const metrics = windowMetrics([
		message([call(1, 1, [{ reason: "no_match" }, { reason: "no_match" }])]),
		message([call(1, 1, [{ reason: "no_match" }])]),
		message([call(1, 0)]),
	]);
	const row = metrics.reasons.find((r) => r.key === "no_match");
	assert.equal(row.calls, 2);
	assert.equal(row.raw, 3);
	assert.ok(Math.abs(row.pct - 2 / 3) < 1e-9);
});

test("discarded-ops arithmetic is all-or-nothing per failed call", () => {
	const metrics = windowMetrics([
		message([call(3, 1, [{ reason: "no_match" }])]),
		message([call(1, 2, [{ reason: "no_match" }, { reason: "no_match" }])]),
		message([call(2, 0)]),
	]);
	// discarded = 3 + 1 = 4 over 2 failed calls.
	assert.equal(metrics.opsDiscardedPerFailedCall, 2);
	// applied ops = 2, so 4 / 2 = 2.
	assert.equal(metrics.opsDiscardedPerAppliedOp, 2);
	assert.equal(metrics.failedCallsGt1Failure, 1);
});

test("per-op hazard compounds the call failure rate over ops per call", () => {
	const metrics = windowMetrics([
		message([call(2, 1, [{ reason: "no_match" }])]),
		message([call(2, 0)]),
	]);
	const bucket = metrics.opsBuckets.find((b) => b.key === "2-3");
	assert.equal(bucket.calls, 2);
	assert.equal(bucket.ops, 4);
	assert.equal(bucket.callFailRate, 0.5);
	assert.ok(Math.abs(bucket.hazard - (1 - Math.sqrt(0.5))) < 1e-9);
});

test("failure chains run per agent stream", () => {
	const failing = message([call(1, 1, [{ reason: "no_match" }])]);
	const ok = message([call(1, 0)]);
	failing.agentID = "child-1";
	ok.agentID = "child-1";
	const metrics = windowMetrics([failing, failing, ok, failing]);
	assert.equal(metrics.chainCount, 2);
	assert.equal(metrics.chainMean, 1.5);
	assert.equal(metrics.chainsGe2Share, 0.5);
});

// -------------------------------------------------------------- taxonomy

const defaultMatch = () => ({
	old_bytes: 10,
	old_lines: 2,
	nonblank_lines: 2,
	lines_found: 1,
	longest_run: 1,
	exact_prefix_lines: 0,
	trim_prefix_lines: 0,
	ws_kind: "none",
	indent_delta_max: 0,
	tabs_vs_spaces: false,
	crlf_mismatch: false,
	unescape_matches: false,
	line_prefix: false,
	matches_original: false,
	match_count: 0,
	read_state: "unchanged",
	turns_since_read: 1,
	in_read_range: "yes",
	locus_line: 5,
	file_lines: 40,
	file_hash_supplied: false,
	truncated: false,
});

const failure = (overrides = {}, reason = "no_match") => ({
	reason,
	match: { ...defaultMatch(), ...overrides },
});

test("taxonomyBucket assigns the first matching bucket", () => {
	const cases = [
		["matches_original", failure({ matches_original: true }), "forgot_own_edit_in_call"],
		["self_mutated", failure({ read_state: "self_mutated" }), "stale_after_own_edit"],
		["external_change", failure({ read_state: "external_change" }), "changed_externally"],
		["never_read", failure({ read_state: "never_read" }), "never_read"],
		// A concrete difference outranks the read state that also matches.
		["self_mutated_whitespace", failure({ read_state: "self_mutated", ws_kind: "internal_spacing" }), "whitespace:internal_spacing"],
		// A CRLF flag is descriptive, not causal, so the read state decides.
		["self_mutated_crlf", failure({ read_state: "self_mutated", crlf_mismatch: true }), "stale_after_own_edit"],
		["self_mutated_escaped", failure({ read_state: "self_mutated", unescape_matches: true }), "encoding:escaped"],
		["self_mutated_line_prefix", failure({ read_state: "self_mutated", line_prefix: true }), "encoding:line_prefix"],
		["whitespace_over_crlf", failure({ ws_kind: "internal_spacing", crlf_mismatch: true }), "whitespace:internal_spacing"],
		["whitespace", failure({ ws_kind: "internal_spacing" }), "whitespace:internal_spacing"],
		// crlf_mismatch is descriptive, and its definition differs between
		// producer versions. Each case keeps the flag and lands where its other
		// features point.
		["crlf_escaped", failure({ crlf_mismatch: true, unescape_matches: true }), "encoding:escaped"],
		["crlf_fabricated", failure({ crlf_mismatch: true, lines_found: 0 }), "fabricated_or_wrong_file"],
		["crlf_real_sequence", failure({ crlf_mismatch: true, lines_found: 2, nonblank_lines: 2 }), "lines_real_sequence_wrong"],
		["crlf_partial_recall", failure({ crlf_mismatch: true }), "partial_recall"],
		["escaped", failure({ unescape_matches: true }), "encoding:escaped"],
		["line_prefix", failure({ line_prefix: true }), "encoding:line_prefix"],
		["outside_read_range", failure({ in_read_range: "no" }), "outside_read_range"],
		["real_sequence", failure({ lines_found: 2, nonblank_lines: 2 }), "lines_real_sequence_wrong"],
		["fabricated", failure({ lines_found: 0 }), "fabricated_or_wrong_file"],
		["partial_recall", failure({ lines_found: 1, nonblank_lines: 3 }), "partial_recall"],
		["ambiguous", failure({ old_lines: 2 }, "ambiguous_match"), "ambiguous:2-3"],
		["ambiguous_short", failure({ old_lines: 1 }, "ambiguous_match"), "ambiguous:1"],
		["stale_read_guard", failure({ match_count: 1 }, "stale_read"), "guard_blocked_matching_edit"],
		["no_match_block", { reason: "no_match" }, null],
	];
	for (const [name, f, want] of cases) {
		assert.equal(taxonomyBucket(f), want, name);
	}
});

test("a guard-blocked stale read outranks whitespace", () => {
	// The old text still matches the file, so the edit would have applied had
	// the read been fresh; that outranks the ws_kind difference it also carries.
	assert.equal(
		taxonomyBucket(failure({ ws_kind: "exact", match_count: 1 }, "stale_read")),
		"guard_blocked_matching_edit",
	);
});

test("a fixture row flagged crlf_mismatch buckets by its line feature", () => {
	const { messages } = analyze({ toolRecords, providerRecords });
	const rows = taxonomyRows(messages, (m) => m.model || "?");
	const total = (bucket) =>
		rows.filter((r) => r.key.split(" | ")[1] === bucket).reduce((n, r) => n + r.n, 0);
	assert.equal(total("encoding:crlf"), 0);
	// The seq 13 row carries the flag with every line found, so it is a real
	// sequence error rather than an encoding cause.
	assert.equal(total("lines_real_sequence_wrong"), 2);
	// The row moved buckets; it did not disappear from the table.
	assert.equal(rows.reduce((n, r) => n + r.n, 0), 14);
});

test("ws_kind exact is never a whitespace bucket", () => {
	// "exact" means the read text matches verbatim, so it is not a whitespace
	// difference. With no guard-match condition it falls through to the
	// controlled line buckets instead of `whitespace:exact`.
	const bucket = taxonomyBucket(failure({ ws_kind: "exact" }));
	assert.notEqual(bucket, "whitespace:exact");
	assert.equal(bucket, "partial_recall");
});

// -------------------------------------------------- filters and baseline

test("baseline windows use the injected ancestry resolver and cache per sha", () => {
	const seen = [];
	const resolveAncestor = (baseline, sha) => {
		seen.push(sha);
		if (sha === "aaaa1111") return false;
		if (sha === "bbbb2222") return true;
		return null;
	};
	const { report } = analyze({ toolRecords, providerRecords, baselineSha: "base", resolveAncestor });
	assert.equal(report.windows.pre_baseline.calls, 2);
	assert.equal(report.windows.post_baseline.calls, 15);
	assert.equal(report.windows.unknown.calls, 0);
	// Two distinct shas, one resolver call each, despite 18 records.
	assert.deepEqual([...new Set(seen)].sort(), ["aaaa1111", "bbbb2222"]);
	assert.equal(seen.length, 2);
});

test("a sha git does not know lands in the unknown window", () => {
	const tool = forRun(toolRecords, "run-attr").map((r) => ({ ...r, build_sha: "deadbeef" }));
	const { report } = analyze({ toolRecords: tool, providerRecords, baselineSha: "base", resolveAncestor: () => null });
	assert.equal(report.windows.unknown.calls, 15);
	assert.equal(report.windows.post_baseline.calls, 0);
});

test("--exclude-run and --model filter before grouping", () => {
	const excluded = analyze({ toolRecords, providerRecords, excludeRun: "run-legacy" });
	assert.ok(excluded.messages.every((m) => m.runID === "run-attr"));
	assert.equal(excluded.report.windows.all.calls, 15);

	const matched = analyze({ toolRecords, providerRecords, model: "gpt-5.6" });
	assert.equal(matched.report.windows.all.calls, 17);
	const none = analyze({ toolRecords, providerRecords, model: "zzz" });
	assert.equal(none.report.windows.all.calls, 0);
});

test("the featured subset keeps only calls carrying a match block", () => {
	const { report, messages } = analyze({ toolRecords, providerRecords });
	assert.equal(report.windows.all.calls, 17);
	assert.equal(report.windows.featured.calls, 13);
	assert.equal(report.windows.featured.features.total, 14);
	assert.equal(messages.flatMap((m) => m.calls).filter((c) => (c.payload.failures ?? []).some((f) => f.match)).length, 13);
});

test("samples come from capture_bodies records and filter by cause", () => {
	const { messages } = analyze({ toolRecords, providerRecords });
	const all = collectSamples(messages, { limit: 10 });
	assert.equal(all.length, 1);
	assert.equal(all[0].cause, "guard_blocked_matching_edit");
	assert.equal(all[0].sample.path, "internal/tool/mutate.go");
});

// ------------------------------------------------------------- feature rates

test("the descriptive crlf_mismatch rate survives on the featured subset", () => {
	const { report } = analyze({ toolRecords, providerRecords });
	const features = report.windows.featured.features;
	assert.equal(features.total, 14);
	// One of the ten no_match failures carries the flag. It stays visible as a
	// rate even though it no longer selects a taxonomy bucket.
	assert.equal(features.by_reason.no_match.rates.crlf_mismatch, 0.1);
});

// ------------------------------------------------------------------ op mix

// opCall is a mutate call record. Pass undefined as ops to omit ops_requested.
const opCall = (ops, extra = {}) => ({
	source: "parent",
	payload: { tool: "mutate", outcome: "ok", ...(ops === undefined ? {} : { ops_requested: ops }), ...extra },
});

test("op mix: a call without ops_requested is no_data, never a zero count", () => {
	const mix = opMixReport([opCall({ move: 2 }), opCall(undefined), opCall("move:2"), opCall(null)]);
	assert.equal(mix.with_data, 1);
	assert.equal(mix.no_data, 3);
	assert.deepEqual(mix.labels, { move: 2 });
});

test("op mix: move batches split into move-only and mixed, keyed by sorted label signature", () => {
	const mix = opMixReport([
		opCall({ move: 2 }),
		opCall({ create: 1, move: 1 }),
		opCall({ move: 1, create: 1 }),
		opCall({ replace: 3 }),
	]);
	const parent = mix.by_source_agent[0].metrics;
	assert.equal(parent.move_calls, 3);
	assert.equal(parent.move_ops, 4);
	assert.equal(parent.move_only, 1);
	assert.equal(parent.move_mixed, 2);
	assert.deepEqual(
		mix.move_signatures.map((r) => [r.key, r.n]),
		[["create:1,move:1", 2], ["move:2", 1]],
	);
	assert.equal(mix.move_signatures[0].metrics.pct, 2 / 3);
});

test("op mix: ops_invalid counts only calls that also carry ops_requested", () => {
	const mix = opMixReport([
		opCall({ invalid: 1 }, { ops_invalid: { not_object: 1 } }),
		opCall(undefined, { ops_invalid: { type_unknown: 5 } }),
	]);
	assert.deepEqual(mix.ops_invalid, { calls: 1, reasons: { not_object: 1 } });
});

test("bash transfers: calls without ops_requested are no_data, and {} is with data", () => {
	const bash = (source, ops) => ({
		source,
		payload: { tool: "bash", ...(ops === undefined ? {} : { ops_requested: ops }) },
	});
	const rows = bashTransferRows([
		bash("parent", { mv: 1 }),
		bash("parent", { mv: 2, rm: 1 }),
		bash("parent", {}),
		bash("parent", undefined),
		{ source: "parent", payload: { tool: "mutate", ops_requested: { move: 9 } } },
	]);
	assert.equal(rows.length, 1);
	assert.equal(rows[0].key, "parent");
	assert.equal(rows[0].n, 4);
	assert.deepEqual(rows[0].metrics, { with_data: 3, no_data: 1, labels: { mv: 3, rm: 1 } });
});

// ------------------------------------------------------------------- CLI

function run(args) {
	return JSON.parse(execFileSync("node", [SCRIPT, ...args], { encoding: "utf8" }));
}

test("CLI mutate --json parses fixtures and reports both groupings", () => {
	const out = run(["mutate", "--dir", FIXTURES, "--json"]);
	assert.equal(out.grouping, "mixed");
	assert.equal(out.windows.all.calls, 17);
	assert.equal(out.windows.featured.calls, 13);
	const terra = out.windows.all.by_model.find((r) => r.key === "gpt-5.6-terra");
	assert.equal(terra.n, 17);
});

test("CLI mutate --samples --cause prints the raw body", () => {
	const out = execFileSync("node", [SCRIPT, "mutate", "--dir", FIXTURES, "--samples", "5", "--cause", "guard_blocked_matching_edit"], { encoding: "utf8" });
	assert.match(out, /internal\/tool\/mutate\.go/);
	assert.match(out, /guard_blocked_matching_edit/);
});

test("CLI mutate refuses --compare", () => {
	assert.throws(
		() => execFileSync("node", [SCRIPT, "mutate", "--dir", FIXTURES, "--compare", "a", "b"], { encoding: "utf8", stdio: "pipe" }),
		(err) => err.status === 1,
	);
});

test("CLI mutate --json reports the op mix of the ops fixtures", () => {
	const mix = run(["mutate", "--dir", OPS_FIXTURES, "--json"]).windows.all.op_mix;
	assert.equal(mix.with_data, 6);
	assert.equal(mix.no_data, 1);
	assert.deepEqual(mix.labels, { create: 3, delete_file: 1, invalid: 2, move: 5, replace: 1, write: 1 });
	assert.deepEqual(
		mix.by_source_agent.map((r) => [r.key, r.n]),
		[["parent", 3], ["sub_agent/code", 2], ["sub_agent/documentor", 2]],
	);
	const parent = mix.by_source_agent[0].metrics;
	assert.equal(parent.move_calls, 2);
	assert.equal(parent.move_only, 1);
	assert.equal(parent.move_mixed, 1);
	assert.deepEqual(parent.move_outcomes, { ok: 1, error: 1 });
	assert.deepEqual(
		mix.move_signatures.map((r) => r.key).sort(),
		["create:1,move:1,replace:1", "delete_file:1,move:1", "invalid:2,move:1", "move:2"],
	);
	assert.deepEqual(mix.ops_invalid, { calls: 1, reasons: { not_object: 1, type_unknown: 1 } });
});

test("CLI mutate text prints the op mix tables", () => {
	const out = execFileSync("node", [SCRIPT, "mutate", "--dir", OPS_FIXTURES], { encoding: "utf8" });
	assert.match(out, /op_mix: with_data=6 no_data=1/);
	assert.match(out, /== mutate all op_mix by source\/agent_type/);
	assert.match(out, /== mutate all move signatures/);
});

test("callFailed treats a non-ok outcome as a failure", () => {
	assert.equal(callFailed({ payload: { outcome: "error", ops_total: 1, ops_failed: 0 } }), true);
	assert.equal(callFailed({ payload: { outcome: "ok", ops_total: 1, ops_failed: 0 } }), false);
});

// Verdicts and the Markdown report for the live compaction bench.

import { isNum } from "./compaction-bench-score.mjs";

export const SANDBOX_NOTE = "not verified (steiner exposes no read-only check)";

function numText(value) {
	if (!isNum(value)) return "not reported";
	return Number.isInteger(value) ? String(value) : value.toFixed(2);
}

function durationText(value) {
	if (!isNum(value)) return "not reported";
	if (value < 1000) return `${Math.round(value)} ms`;
	return `${(value / 1000).toFixed(1)} s`;
}

function cacheNote(family, probeOk) {
	if (family === "anthropic" && probeOk !== true) return "cache not reported: the anthropic probe did not confirm cache control";
	return "cache not reported: some calls report no cache counters";
}

/** Judge one alias's aggregate into a verdict label, cache state and reasons. */
export function verdict({ summary, informational, probeOk, family }) {
	const cacheChecked = isNum(summary.costPerTurn) && !(family === "anthropic" && probeOk !== true);
	const cache = cacheChecked ? "checked" : "no cache verdict";

	if (!summary.valid) return { label: "INVALID", cache, reasons: [summary.invalidReason ?? "run invalid"] };
	if (summary.recallInvalid) return { label: "INVALID", cache, reasons: ["a fixture file was read again after a compaction"] };
	// A 0/N recall measures nothing about continuity, so it is not a usable run.
	if (!isNum(summary.exact) || summary.exact === 0) return { label: "INVALID", cache, reasons: ["recalled nothing"] };

	if (informational) {
		return { label: "INFORMATIONAL", cache, reasons: ["informational alias: no pass or fail verdict"] };
	}

	const reasons = [];
	if (!cacheChecked) reasons.push(cacheNote(family, probeOk));
	// A max-turn stop stays scored, so name it here rather than invalidating the run.
	const maxTurnsRuns = summary.maxTurnsHitRuns ?? 0;
	if (maxTurnsRuns > 0) reasons.push(`max turns hit in ${maxTurnsRuns} run(s)`);
	return { label: "MEASURED", cache, reasons };
}

const COST_LABELS = {
	anthropic: "uncached + 1.25*write + 0.1*read",
	openai: "uncached + 0.1*read",
};

function continuityCell(agg) {
	if (agg.recallInvalid) return "invalid";
	const base = `${agg.exact}/${agg.total}`;
	const lostAt = Array.isArray(agg.lostAt) ? agg.lostAt : [];
	return lostAt.length > 0 ? `${base} (lost: ${lostAt.join(", ")})` : base;
}

function probeLine(result) {
	if (result.family !== "anthropic") return null;
	if (!result.probe) return "Probe: not run";
	if (result.probe.ok) return "Probe: ok";
	return `Probe: failed (${result.probe.reason})`;
}

// Table rows in render order; the cost row names the alias's weight formula.
const METRIC_ROWS = [
	{ label: () => "turns", value: (agg) => numText(agg.turns) },
	{ label: () => "max turns hit", value: (agg) => numText(agg.maxTurnsHitRuns) },
	{ label: () => "compactions", value: (agg) => numText(agg.compactions) },
	{ label: () => "emergency compactions (applied)", value: (agg) => numText(agg.emergencyCompactions) },
	{ label: () => "compaction failures", value: (agg) => numText(agg.compactionFailures) },
	{ label: () => "emergency failures (recorded stages, lower bound)", value: (agg) => numText(agg.emergencyFailures) },
	{ label: () => "rebases", value: (agg) => numText(agg.rebases) },
	{ label: () => "plain fallbacks", value: (agg) => numText(agg.plainFallbacks) },
	{ label: () => "max segments", value: (agg) => numText(agg.maxSegments) },
	{ label: () => "retained tail median", value: (agg) => numText(agg.retainedTailMedian) },
	{ label: () => "retained tail max", value: (agg) => numText(agg.retainedTailMax) },
	{ label: () => "cached tokens", value: (agg) => numText(agg.cachedTokens) },
	{ label: () => "uncached input tokens", value: (agg) => numText(agg.uncachedTokens) },
	{ label: (result) => `cost proxy per turn (${COST_LABELS[result.family]})`, value: (agg) => numText(agg.costPerTurn) },
	{ label: () => "wall clock", value: (agg) => durationText(agg.wallClockMs) },
	{ label: () => "summed call duration", value: (agg) => durationText(agg.durationMs) },
	{ label: () => "ttft p50", value: (agg) => durationText(agg.ttftP50Ms) },
	{ label: () => "ttft p95", value: (agg) => durationText(agg.ttftP95Ms) },
	{ label: () => "call duration p50", value: (agg) => durationText(agg.durationP50Ms) },
	{ label: () => "call duration p95", value: (agg) => durationText(agg.durationP95Ms) },
	{ label: () => "provider retries", value: (agg) => numText(agg.providerRetries) },
	{ label: () => "rate limited failures (429)", value: (agg) => numText(agg.providerRateLimited) },
	{ label: () => "provider error outcomes", value: (agg) => numText(agg.providerErrors) },
	{ label: () => "continuity", value: continuityCell },
];

function renderAlias(result) {
	const summary = result.summary;
	const lines = [
		`### ${result.alias} (${result.family})`,
		"",
		"| metric | value |",
		"| --- | --- |",
		...METRIC_ROWS.map((row) => `| ${row.label(result)} | ${row.value(summary)} |`),
		"",
		`Verdict: ${result.verdict.label} (cache: ${result.verdict.cache})`,
		...result.verdict.reasons.map((reason) => `- ${reason}`),
	];
	const probe = probeLine(result);
	if (probe) lines.push(probe);
	return lines.join("\n");
}

/** Render one Markdown table per alias with metric rows, verdict and probe lines. */
export function renderTable(results) {
	return results.map(renderAlias).join("\n\n");
}

/** Render the full results.md text for one bench run. */
export function renderResults({ opts, results, sandbox, timestamp }) {
	return [
		"# Compaction bench",
		"",
		`- generated: ${timestamp}`,
		`- steiner: ${opts.steiner}`,
		`- threshold: ${opts.threshold}`,
		`- context window: ${opts.contextWindow ?? "alias default"}`,
		`- seed: ${opts.seed === null ? "repeat number" : `${opts.seed} + repeat - 1`}`,
		`- files: ${opts.files}`,
		`- padTokens: ${opts.padTokens}`,
		`- maxTurns: ${opts.maxTurns}`,
		`- repeat: ${opts.repeat}`,
		`- sandbox: ${sandbox}`,
		"",
		renderTable(results),
		"",
	].join("\n");
}

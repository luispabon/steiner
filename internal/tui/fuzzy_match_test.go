package tui

import (
	"reflect"
	"testing"

	"github.com/luispabon/steiner/internal/fuzzymatch"
)

type rankEntry struct {
	id string
	a  string
	b  string
}

func rankFields(e rankEntry) []string { return []string{e.a, e.b} }

func rankIDs(hits []fuzzyHit[rankEntry]) []string {
	ids := make([]string, 0, len(hits))
	for _, hit := range hits {
		ids = append(ids, hit.entry.id)
	}
	return ids
}

func TestFuzzyRankOrder(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		entries []rankEntry
		query   string
		tiered  bool
		want    []string
	}{
		{
			name:    "untiered orders by best field score",
			entries: []rankEntry{{id: "mid", a: "x-plan-y", b: "zz"}, {id: "prefix", a: "zz", b: "plan"}},
			query:   "plan",
			want:    []string{"prefix", "mid"},
		},
		{
			name:    "untiered equal scores break to lower field",
			entries: []rankEntry{{id: "second", a: "zz", b: "plan"}, {id: "first", a: "plan", b: "zz"}},
			query:   "plan",
			want:    []string{"first", "second"},
		},
		{
			name:    "tiered ranks lowest matching field before score",
			entries: []rankEntry{{id: "fieldB", a: "zz", b: "plan"}, {id: "fieldA", a: "x-plan-y", b: "zz"}},
			query:   "plan",
			tiered:  true,
			want:    []string{"fieldA", "fieldB"},
		},
		{
			name:    "tiered orders by score within a field",
			entries: []rankEntry{{id: "mid", a: "x-plan-y", b: "zz"}, {id: "prefix", a: "plan", b: "zz"}},
			query:   "plan",
			tiered:  true,
			want:    []string{"prefix", "mid"},
		},
		{
			name:    "equal scores keep input order",
			entries: []rankEntry{{id: "c", a: "plan"}, {id: "a", a: "plan"}, {id: "b", a: "plan"}},
			query:   "plan",
			want:    []string{"c", "a", "b"},
		},
		{
			name:    "non-matching entries are dropped",
			entries: []rankEntry{{id: "no", a: "zz", b: "yy"}, {id: "yes", a: "plan"}},
			query:   "plan",
			want:    []string{"yes"},
		},
		{
			name:    "empty query keeps input order",
			entries: []rankEntry{{id: "b", a: "zz"}, {id: "a", a: "yy"}},
			query:   "",
			want:    []string{"b", "a"},
		},
		{
			name:    "whitespace query keeps input order",
			entries: []rankEntry{{id: "b", a: "zz"}, {id: "a", a: "yy"}},
			query:   " \t ",
			tiered:  true,
			want:    []string{"b", "a"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := rankIDs(fuzzyRank(tt.entries, tt.query, rankFields, tt.tiered))
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("fuzzyRank order = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFuzzyRankReportsMatchedFieldAndPositions(t *testing.T) {
	t.Parallel()
	hits := fuzzyRank([]rankEntry{{id: "x", a: "zz", b: "plan"}}, "pl", rankFields, false)
	if len(hits) != 1 {
		t.Fatalf("fuzzyRank hits = %d, want 1", len(hits))
	}
	if hits[0].field != 1 {
		t.Fatalf("matched field = %d, want 1", hits[0].field)
	}
	if want := []int{0, 1}; !reflect.DeepEqual(hits[0].positions, want) {
		t.Fatalf("positions = %v, want %v (offsets within field b)", hits[0].positions, want)
	}
}

func TestFuzzyRankEmptyQueryHasNoFieldOrPositions(t *testing.T) {
	t.Parallel()
	hits := fuzzyRank([]rankEntry{{id: "x", a: "zz"}}, "  ", rankFields, true)
	if len(hits) != 1 {
		t.Fatalf("fuzzyRank hits = %d, want 1", len(hits))
	}
	if hits[0].field != -1 || hits[0].positions != nil || hits[0].score != 0 {
		t.Fatalf("empty query hit = field %d score %d positions %v, want field -1, score 0, nil positions",
			hits[0].field, hits[0].score, hits[0].positions)
	}
}

func TestFuzzyMatchSlashItems_ReordersByField(t *testing.T) {
	t.Parallel()
	items := []slashOverlayItem{
		{command: "/other", name: "Other", desc: "plan your work"},
		{command: "/plan", name: "Plan", desc: "do things"},
	}
	results, matchData := fuzzyMatchSlashItems(items, "/plan")
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	// /plan should rank first because it's a command match
	if results[0].command != "/plan" {
		t.Fatalf("expected first result to be /plan, got %s", results[0].command)
	}
	if want := []int{1, 2, 3, 4}; !reflect.DeepEqual(matchData[0].commandIndexes, want) {
		t.Fatalf("command indexes = %v, want %v", matchData[0].commandIndexes, want)
	}
}

func TestFuzzyMatchSlashItems_CommandRanksAboveHigherScoringDescription(t *testing.T) {
	t.Parallel()
	const query = "plan"
	cmdItem := slashOverlayItem{command: "/my-plan-tool", name: "Tool", desc: "zz"}
	descItem := slashOverlayItem{command: "/other", name: "Other", desc: "plan your work"}

	// Precondition: the description match scores higher on its own, so only the
	// field tier can put the command row first.
	cmdScore, _, _ := fuzzymatch.NewPattern(query).Match(cmdItem.command)
	descScore, _, _ := fuzzymatch.NewPattern(query).Match(descItem.desc)
	if descScore <= cmdScore {
		t.Fatalf("precondition failed: desc score %d must exceed command score %d", descScore, cmdScore)
	}

	results, matchData := fuzzyMatchSlashItems([]slashOverlayItem{descItem, cmdItem}, query)
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	if results[0].command != cmdItem.command {
		t.Fatalf("expected command row first, got %s", results[0].command)
	}
	if want := []int{4, 5, 6, 7}; !reflect.DeepEqual(matchData[0].commandIndexes, want) {
		t.Fatalf("command indexes = %v, want %v", matchData[0].commandIndexes, want)
	}
	if len(matchData[1].commandIndexes) != 0 || len(matchData[1].descIndexes) == 0 {
		t.Fatalf("description row should highlight desc only, got %+v", matchData[1])
	}
}

func TestFuzzyMatchSlashItems_EmptyQuery(t *testing.T) {
	t.Parallel()
	items := []slashOverlayItem{
		{command: "/a", name: "A", desc: "a"},
		{command: "/b", name: "B", desc: "b"},
	}
	results, matchData := fuzzyMatchSlashItems(items, "/")
	if len(results) != 2 {
		t.Fatalf("expected 2 results for empty query, got %d", len(results))
	}
	for i := range matchData {
		if len(matchData[i].commandIndexes) != 0 || len(matchData[i].nameIndexes) != 0 || len(matchData[i].descIndexes) != 0 {
			t.Fatalf("expected empty match data for empty query at %d", i)
		}
	}
}

func TestFuzzyMatchSlashItems_NoMatches(t *testing.T) {
	t.Parallel()
	items := []slashOverlayItem{
		{command: "/a", name: "A", desc: "a"},
	}
	results, _ := fuzzyMatchSlashItems(items, "/zzz")
	if len(results) != 0 {
		t.Fatalf("expected 0 results for non-matching query, got %d", len(results))
	}
}

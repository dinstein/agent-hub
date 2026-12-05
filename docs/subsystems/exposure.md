# Naming and exposure

`internal/router` aggregates several servers into one namespaced catalogue and owns the only legal
reverse lookup. `internal/discovery` decides which names a session is shown across the three modes.
`internal/discovery/toolsig` renders a schema into one line. None of them executes anything.

Two disciplines run through all three:

1. **An exposed name is an opaque handle.** Names are `sanitize(serverID) + "__" + sanitize(rawTool)`,
   but a server id or a tool name may itself contain `__`, so splitting is ambiguous and banned
   repository-wide. Every reverse mapping goes through `router.RouteOf`.
2. **A tool crosses this hub whole.** `mcp.ToolDef` carries every member the specification gives a
   `Tool`, and schemas, annotations, icons and `_meta` all travel as raw JSON. A member this facade
   failed to name would be a member the downstream published and the client never saw.

## internal/router

Live aggregation and cache aggregation run through the **same** `build` core, so a cache-served
`tools/list` cannot drift from the live catalogue. `*Router` is an immutable snapshot, atomically
pointer-swapped on change.

**`RouteOf` is the only legal reverse mapping**: a pure map lookup with zero string parsing. `Lookup`
yields a nil `*downstream.Server` for cache-built entries — listable and routable, but **not callable**.
`LookupProvider` returns true only for host-supplied entries, so a caller cannot mistake a real server's
tool for one the host serves.

**Splitting on `__` is banned repository-wide.** Even the gateway's "does this name have a route" check
goes through `RouteOf`. `discovery.IsBareName` is the only place in the repository that inspects `__`,
and its result is used only for logging.

**Exposed name generation is a deterministic three-part rule.** `sanitize` replaces every rune outside
`[a-zA-Z0-9_-]` with `_`. Collisions take `_2`, `_3` … ordered by ascending raw tool name with server id
as secondary key, and if a suffixed name is itself taken the scan continues upward; base names iterate in
sorted order. Same servers, tools and policy produce the same names and the same `List` order, locked by
golden tests.

**Aggregation applies no policy.** The catalogue is the full surface every configured server offers;
narrowing happens once, above it, in `internal/scope`. Filtering at aggregation renumbered the collision
suffixes of a dropped tool's neighbours, so switching one tool off could silently change another tool's
exposed name.

**Providers aggregate under exactly the same rules** — same name generation, same collision suffixes,
same provenance, same scope intersection, same `pipeline.Execute`; only the source of the bytes differs.
`BuildWith` appends providers **after** servers, so a provider id colliding with a server id reports a
duplicate and the configured server wins.

**`Catalog` is keyed by RAW tool names only.** It is the snapshot `internal/scope` intersects against;
exposed names never appear in it. `CatalogOf` skips nil servers, so a vanished server contributes no
tools and the scope layer treats "does not exist" as "not visible". This `Catalog` and `internal/catalog`
— the curated server catalogue — are different things.

## internal/discovery

`Visible(rt, es)` projects the router catalogue through the session's effective scope using
`pipeline.ScopeAllows`, **the same predicate as the pipeline's scope gate**; `New(Options)` freezes that
set into an immutable `Surface`. `SearchGuard` deliberately does not belong to `Surface`: guard state is
per-session, must outlive catalogue rebuilds, and yet must be reset on a scope change, so its lifecycle
is the gateway's.

The modern Streamable HTTP surface further omits tools whose `x-mcp-header` annotations have
no valid wire representation, including tools discovered over stdio or legacy transports.
The binding is chosen per request so a legacy HTTP session sharing the same gateway can still
list and call those tools. Full, grouped and lazy discovery all use that request's filtered surface.
A direct modern call naming such a tool fails schema validation after the configured gates.

**One scope, three enforcement points.** `tools/list`, `search_tools`' candidate filtering and
`call_tool`'s route validation all read the same `*scope.EffectiveScope`, and this package never
re-derives visibility. `describe_tool` goes through the same `byExposed` map, so it is **structurally**
incapable of revealing a tool that search hid — a property of the code, not a rule anyone has to
remember.

**Unknown names fail closed.** `Classify`'s order is fixed: meta names where the mode allows them,
grouped aggregate names, the visible tool set, then Unknown. An unknown bare name is treated like any
other unknown, and under a cold catalogue every name is unknown. `exposesMeta` is narrower than
`IsMetaName`: `call_tool` while variants are on, and the three variants while variants are off, were
never **listed** to this session, so classifying them as meta would open a door the client cannot see.

### The three modes

- **full**: every visible tool, listed as-is.
- **grouped**: one `<server>_tools` aggregate per visible server plus one `call_tool`. The tool *count*
  collapses — the expensive part of full is schemas, and grouped ships none — yet the agent still need
  not search: each aggregate's description **names** that server's tools, up to 40, with an overflow note
  saying how many more and how to get them. Discovery stays exact, and only the schema is deferred by one
  round trip. `call_tool` is placed last, so the entries the agent should read first lead.
- **lazy**: the five meta-tools in frozen order, plus pinned tools. A pinned tool whose exposed name
  collides with a meta name is dropped: the meta face must never be shadowed. Today every
  router-generated name contains `__` and cannot collide, but the rule is enforced, not assumed.

**The five meta-tool names and schemas are both ABI**: `status`, `search_tools`, `describe_tool`,
`call_tool`, `fetch_result`. Schemas are written as literals rather than marshaled from structs precisely
so those exact bytes are reviewable and golden-testable — agents are sensitive to wording. All meta-tool
arguments decode with `DisallowUnknownFields`: a misspelled argument must be a loud, recoverable error
and never a silently ignored field that lets the agent believe it got something it did not.

**`call_tool` and `fetch_result` have no handler in this package, by design.** Execution must go through
`internal/pipeline` and pagination through `internal/shaping`, so this package stops at `Resolve` and
`Parse`.

**Determinism is a contract.** Exposure set, ordering, summary truncation and every user-visible string
are frozen by golden tests. Ties break on ascending exposed name and never rely on map iteration order;
scores are integers precisely so a tie is exactly decidable.

### Intent variants

Lazy mode's single `call_tool` can be split into `call_tool_read` / `call_tool_write` /
`call_tool_destructive`, buying exactly one thing: clients whose permission UI can only allow or deny a
whole tool can allow `call_tool_read` while still requiring confirmation for writes.

Validation uses **equality**, not coverage. If the destructive variant also accepted read tools, each
variant would be a superset of those below it and allowing the top one would silently grant everything —
the exact property the split exists to make visible. Each tool has one correct door and the rejection
text names it; `callWithFor` is the only place making that choice and `ResolveCallVariant` enforces the
same derivation at the entry point, so the pointer given to the agent and the check it must pass cannot
disagree. Tools with no annotations fall to the destructive variant. The switch goes into `Key.Variants`,
because it changes `tools/list` output while touching neither generation nor scope hash.

### SearchGuard

A new top name sets streak 1; the same top increments it; no results, any non-search action, or a scope
change resets it. Escalation to an imperative message needs streak ≥ 3 **and** score ≥ 30. Two
asymmetries are deliberate:

- **A low-confidence top still advances the streak but never escalates.** Forcing an agent to call a tool
  the ranker itself doubts turns a weak guess into an instruction; if a later identical search scores
  above the line, the accumulated streak escalates immediately.
- **Escalation does not clear the streak.** Only doing something else clears it, because the guard tracks
  a loop and it is not over until the loop is over.

### The ranker and its budget

`weightName` 10, `weightTitle` 6, `weightServer` 4, `weightDesc` 2, `weightParam` 1, multiplied by
`exactFactor` 3 or `prefixFactor` 1,
plus a `coverageBonus` of 5 rewarding coverage of more **distinct** query terms. Each term contributes at
most once per field and occurrence counts are ignored, so stuffing repeated words into a description buys
nothing; `minPrefixLen` 2 keeps single-letter terms from matching everything. `ConfidenceThreshold` = 30
is calibrated so "confident" means "the query literally names this tool": an exact tool-name term match
scores 35, a description-only exact match 11, a name-prefix-only match 15. Zero-scoring candidates are
discarded.

**Ranking changes are measured, not argued.** `TestSearchRecall` ranks a hundred labelled queries
against `testdata/recall_catalog.json`, a catalogue of invented servers shaped like real ones (snake_case,
camelCase and kebab-case names, titles, parameter schemas, Chinese descriptions), and freezes each
query's result with recall@1 and recall@5 in `testdata/recall.txt`. Its diff is what a ranking change
gained and cost. The query set keeps what no lexical ranker can answer, synonyms and queries in a
language the descriptions are not written in, so those show up as gains if anything ever answers them.

**Five fields are searched: the raw name, the title, the server id, the description and the top-level
parameters** (`fields.go`). The title is the `title` member, or the one in `annotations` where only that
is set; it counts as the name for the floors below. The parameters are each top-level property's name,
description and string enum values, read in name order; they count toward coverage but are not the name.
`list open issues with label bug` names a tool by what it takes — a `labels` parameter, an `open` state —
as often as by what it is called. Everything here is text a downstream server wrote, so each field has a
bound that a hostile server cannot widen: `MaxTitleTokens` 16 and `MaxParamTokens` 256, beside
`MaxDescriptionTokens`. Failure direction: **a title or a parameter can make a tool rank, never make it
named.** Only the name tiers below name a tool, so no text a server adds to these fields can turn a search
into a SearchGuard instruction; the worst it buys is a place in a list the agent still chooses from.

**What is matched is the query's content terms, not its every word.** A closed list of English stop
words (`a`, `the`, `of`, `to`, `my`, `please`, `tool` …) is dropped before ranking; a query made only of
them matches nothing. Verbs and qualifiers that some tool's name uses — `list`, `get`, `all`, `new` —
are deliberately not on it. Sentence-shaped queries are what agents actually write, and before the list
`take a screenshot of the page` matched every tool whose description held `the`, `of` or `a`.

**Words are split where their case changes, as well as at separators** (`camelBoundary`). Tool names
are written in camelCase as often as in snake_case, and `getTicket` kept whole was one token no query
word equals: the name, the heaviest field, scored only through a prefix of its first word, so
`get ticket details` ranked a snake_case `get_issue` above it. A capital after a lower-case letter or a
digit starts a word (`getTicket`, `s3Bucket`), and so does the last capital of an acronym followed by
a lower-case letter (`HTTPRequest` is `http request`). An all-capital word (`NOW`, `PM25`) and a digit
after a letter (`oauth2`) stay whole. Queries and names go through the same `tokenize`, so `getTicket`
typed as a query is also the full name of that tool. Indexed text (`indexWords`) also keeps each split
run whole, after its pieces: split alone, `JavaScript` in a description became `java script`, and the
query `javascript`, one lower-case word with no case to split at, stopped finding it. A brand inside a
longer camel-case name (`runJavaScript`) is still indexed only as its pieces and the whole name.

**A query that is a tool's full name is a request for that tool, not a bag of words.** Before any word
is dropped, the query's tokens are compared with each tool's exposed name and raw name, tokenised the
same way (`nameKey`: case and separators ignored, so `fs__read_file`, `read_file`, `readFile` and
`FS read file` all qualify). Matches sort ahead of every term match — a query equal to an exposed name byte for byte
first, then exposed-name keys, then raw-name keys — whatever their scores. The literal tier exists
because the key is not injective: `fs__read_file` and `fs__read__file` are two handles with one key,
and the query spelling one exactly must not get the other. The tiers exist at all because on terms
alone `fs__read_file_metadata` can outscore the `fs__read_file` the query spelled out, and `about` is all
stop word. A full-name match is scored on every token with no floor. It names its tool only when it is
the only such match: a literal match always is, while the two key tiers count together, because a
query that keys to one tool's exposed name and to another's raw name (`read file` against `read__file`
and `fs__read_file`) means two complete names. Two servers sharing a raw name are likewise both listed
and neither is escalated to.

**A candidate must clear two floors.** It matches at least two thirds of the content terms, rounded up
(`coverageNeeded`: 1→1, 2→2, 3→2, 4→3); and unless it matches every one of them, at least one match is on
its tool name, title or server id. A tool the query reaches only partly, and only through its description
or parameters, does something else. Without the floors any one shared word qualified, so a four-word query returned a
quarter of the catalogue and put an unrelated tool first whenever that one word sat in its name.

**When nothing clears the floors, an exact tool-name term still answers.** `take a screenshot of the
page` has three content terms, and a tool called `capture_screenshot` matches only one of them. A tool
that fails the floors but has a term equal to a token of its name is kept as a fallback; fallbacks are
returned only when no other candidate exists, so they never displace one that cleared the floors, and
they are never named, so SearchGuard cannot turn one word of three into an instruction.

**Inflection is matched by `stem`, a one-suffix stripper, not a stemmer.** It removes the longest of a
fixed list (`-ations`, `-ation`, `-ating`, `-ated`, `-ates`, `-ings`, `-ions`, `-ate`, `-ing`, `-ion`,
`-ers`, `-es`, `-ed`, `-er`, `-s`, `-e`) that leaves at least four bytes, so `searching`/`search`,
`generation`/`generate` and `files`/`file` meet. Three spelling rules cover the plurals and
participles that suffix removal alone misses: `-ies` becomes `-y` (`queries`/`query`), a bare `-s` is
not taken from `-ss` or `-us` (`process` and `status` stay whole and meet `processes`, `statuses`
through `-es`), and a consonant doubled before `-ing`, `-ed` or `-er` is undoubled (`running`/`run`)
unless it is `l`, `s` or `z`, which the base doubles itself (`calling`/`call`). Prefix matching alone covered only the query being the
shorter word, and with a coverage floor in force `searching the web` found nothing. The stripper errs
toward merging (`state` and `station` both reduce to `stat`), which is why a stem match scores as a prefix
match and never names a tool. Non-ASCII tokens are not stemmed.

**Scripts written without spaces are matched by bigrams, with no dictionary** (`cjk.go`). Han,
Hiragana, Katakana and Hangul runs used to be one token each, so `帮我截个图` was looked for whole and found
nothing, and a Chinese description was reachable only by a query equal to one entire run between its
punctuation. Now `tokenize` splits where such a script meets another (`截图screenshot` is two tokens); a
query run is cut at function runes (`stopRunes`: 我, 帮, 个, を …) into pieces, and okurigana — a
hiragana run after kanji or katakana — is dropped, so `撮って` in a query meets `撮る` in a description
through `撮`; the index holds every rune
and every two-rune window of a run; and a piece matches a field exactly when all its bigrams are there,
weakly when at least half are, or — one rune long — when that rune is. A Hangul piece that hits no
bigram still matches weakly on its first syllable, because Korean writes a verb's ending as further
syllables (`읽기`, `읽습니다`); a Chinese piece gets no such fallback, since sharing a first character
usually means a different word. Runes that also begin real words
(下 in 下载, 能 in 功能) are kept off the stop list, because cutting there loses the word. A spaceless term
counts toward coverage only for a tool that has such text, so `截图 read file` is `read file` to an
English-only tool. The other direction holds too: the floors also pass when either script's terms clear
them alone, so a tool described only in Chinese is not dropped from `截图 screenshot` for missing the
English word — a mixed query usually says one thing twice. The grams of one field stop at `maxSpacelessGrams` (4 × `MaxDescriptionTokens`): a run
has no spaces to bound it, and a hostile description could otherwise be one run of a hundred thousand
runes. The bound is applied while grams are generated, each rune followed by the bigram it starts, so it
cuts the tail of a run: emitting every unigram first let a long run spend the budget before its first
bigram, and lengthening only the end of a description turned a query for its opening words into a miss. `FuzzSearchQuery` drives both the query and the description through this path.

**Confidence needs a complete name, not only a score.** Three description-only exact matches sum to
33, past the threshold, so the score alone could not keep the promise above. Nor can an exact term in
a name: `report` is a token of both `read_report` and `delete_report`, and their descriptions would
decide which one the guard ordered called. `confidenceOf` hands SearchGuard the top score only when the
query is that tool's complete name and no other's — a literal match, or the only key match, as above —
and zero otherwise; partial name matches still rank as before. A named top is passed at no less than
the threshold, since a raw name of one CJK rune scores only 15 yet is as complete a name as `about`. A spaceless piece never names either: all its bigrams lying in a
name is a substring test, and `报告` lies in `读取报告` and `删除报告` alike. The reported score and the
ranking are untouched; only the guard's evidence is narrowed, because an escalation turns a guess into
an instruction. Failure direction: **fail-closed toward not escalating** — a missed escalation costs
the agent one more search, a wrong one sends it to the wrong tool.

**Query validation and privacy.** `MaxQueryBytes` 512, `MaxQueryWords` 64, `MaxDescriptionTokens` 256 on
the index side, so a malicious server cannot make every search expensive with a megabyte-long
description. Check order is fixed — empty, bytes, words — so a query violating two limits always reports
the same code. `Query` deliberately does not retain the original text, and `Trace` records only the
query's **metrics**: a search query is free text the agent composed and may carry secrets, paths or an
injected payload, while tool names and scores are safe because they come from the catalogue. Adding a
field to that struct is a privacy decision, and the golden test fails the moment someone adds a content
field.

**No hit carries a schema.** Each carries a one-line compact signature; rank 1 additionally carries the
full description, and the rest carry a 140-byte summary — a byte bound rather than a rune count, because
what is defended is a token budget and only a byte bound also holds for CJK, with truncation landing on a
rune boundary. The `lossy` flag is the pointer to "a describe round trip will tell you something new".

**A miss names what exists, as search material** (`missReply`). A search that matches nothing used to
answer one line pointing at `status`: a round trip that returns counts alone, while an agent told only
"nothing matched" gives up or calls whatever it guessed. The reply now says not to call a tool only
because its name sounds close, then lists each visible server with its tool count and as many **raw**
tool names as fit — never exposed names, so nothing in it invites building a handle by hand. Servers come
in sorted order, each given an equal share of the bytes still unspent (a short server's leftover passes
on), names in `RawTool` order and then `and N more`; a server whose line does not fit is skipped and
counted at the end, so one long id sorting first cannot hide every server after it. The whole
is at most `MissReplyMaxBytes` (2000), with the closing pointer to `status` always kept. Only visible tools
are named — the set grouped mode already lists — and the query is never echoed.

**`describe_tool`'s one error, no oracle.** Of the conceivable per-id errors — not found, invisible, not
offered by this server — only `not_found` is emitted: distinguishing them would turn `describe_tool` into
an oracle enumerating the part of the catalogue deliberately not shown. `fetch_result` follows the same
rule for cursors and `ResolveCall` for names. `MaxDescribeTools` = 5, and exceeding it is an error rather
than a silent truncation, which would let the agent believe it saw everything it asked for. A call where
none of the ids resolve still returns a **non-error** reply: the call was well-formed, and a protocol
error would deny the agent the remediation text.

### Tasks are unimplemented, and loudly so

MCP 2025-11-25 added tasks as an experimental feature: a tool may declare `execution.taskSupport`, and
where it is `"required"` a server MUST answer −32601 to a client that does not invoke it as a task.
AgentHub sends no `task` param and declares no `tasks` capability, so every call to such a tool earns
that −32601 — relayed upstream verbatim with its code, and logged at Warn.

That is the specification's own prescribed failure rather than a silent one, which is why **the tool is
still listed**: filtering it out would reproduce the worst failure this layer knows, a tool absent from
the catalogue with nothing in the log. What the catalogue does carry is `execution` itself, forwarded
raw, because it is the only thing that explains the refusal. The member exists in 2025-11-25 alone:
2026-07-28 moved tasks into a capability extension and dropped it from `Tool`, which is why its absence
reads as a missing feature and is not one.

## internal/discovery/toolsig

Renders a tool's JSON Schema into a one-line compact signature, dropping the cost of one search result
from a whole schema to one line. `Cache` memoizes by input fingerprint and `Shared()` is the
process-level instance catalogue indexing warms, so a session's first search pays a map lookup instead of
N schema walks.

**The grammar is frozen**, locked by `testdata/signatures.golden`, and two markers carry the meaning:

- **`?` marks optional parameters, not required ones.** The inverse would work too; optional is marked
  because they are the minority in practice, so the marker is rarer and the line shorter.
- **`~` is an honesty marker**: the signature cannot fully state this parameter — a collapsed nested
  object, a truncated enum, an oversized default, a union type, a surviving `$ref`, or a name in
  `required` with no schema at all. It is the pointer to "describe_tool will tell you more".

**Parameter order is the only deterministic choice available**: required parameters in the verbatim order
of the `required` array, then optional ones sorted by ascending bytes. JSON member order does not survive
decoding into a Go map, and `required` is the only ordering signal the schema carries.

**Nesting expands exactly one level** — `obj{key,key}` at the top with keys sorted and capped at four,
plain `obj` deeper, `arr<obj>` for an array of objects; both collapses set `~`. `$ref` is not resolved:
`internal/router` inlines refs first, and anything surviving renders as `any~` rather than being chased,
which would mean this package holding a schema store.

**Failure direction: better to say less than to say more.** Every unsupported construct becomes
`TypeAny` plus `lossy`, because a signature that says less than it knows is recoverable through
`describe_tool` and one that says more is not. An unparseable schema renders uniformly as
`name(~) -> type` — one shape, no guessing.

**The length budget truncates required-first**, closing with `…+N more`; since optional parameters sort
last, dropping from the tail drops them first. **The tool name is never truncated** — it is the key the
agent calls with, and a truncated key is worse than a long line.

**Cache eviction is clear-everything-when-full, not LRU.** The access pattern is "the same few hundred
fingerprints hit repeatedly until the catalogue changes": LRU bookkeeping costs more than an occasional
clear-and-re-render, and a clear cannot leak stale entries the way a mis-ordered LRU can.

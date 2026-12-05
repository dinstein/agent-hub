# Result budget

## Three rulings fix the shape of the feature

The first page retains `structuredContent` because consumers rely on the advertised output
schema. The recovery trailer remains readable even when the budget is smaller than the trailer.
Cursor IDs are guessable, so every cursor miss has the same response.

## The budget is fail-open throughout

Preserving a caller’s result is more important than its byte budget. A page and its recovery
trailer must save bytes together. Reformatting runs before pagination so continuation pages
use the same notation as the first page.

## Two stores, one wired

Each gateway currently owns a `MemStore`. Separate stores isolate current sessions before
the owner check runs. A shared store would make owner validation the isolation boundary.
See [decision 0002](../decisions/0002-shaping-cache-is-plain-files.md) for the file store rationale.

## internal/shaping/toonenc

TOON is a display encoding. It trades scalar type information for brevity, so machine-readable
values stay in JSON. See [decision 0004](../decisions/0004-toon-and-signature-grammars.md).

## Current assembly status

- `fetch_result` accepts `limit` for wire compatibility. Continuation pages use the original budget.
- `Reformat` runs on delivery. Governance has no setting that selects TOON.

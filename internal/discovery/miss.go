package discovery

import (
	"strings"
)

// MissReplyMaxBytes bounds the reply to a search that matched nothing. A
// byte bound, like SummaryMaxBytes, because what is defended is a token
// budget and only bytes also hold for names in CJK.
const MissReplyMaxBytes = 2000

const (
	missHead = "no tool matches this query. Do not call a tool only because its name sounds " +
		"close to what you need. The tools visible to this session, by server — search again " +
		"with words from these names:\n"
	missTail = "call " + MetaStatus + " for the count per server."
	// missTailReserve is held back for the "and N more servers" line and the
	// tail, so the server lines can never push the reply past the bound.
	missTailReserve = 64
)

// missReply is what a search that matched nothing says. It used to be one
// line pointing at status, which costs a round trip and answers with counts
// alone; an agent told only "nothing matched" either gives up or calls
// whatever it guessed. This names what exists instead — as search material,
// not as call handles: raw tool names, never exposed names, so nothing here
// invites splitting or reassembling a handle (RouteOf is the only way back).
//
// Only visible tools are named, the set tools/list in grouped mode already
// shows this session, so the reply reveals nothing search would not. It
// never echoes the query (Trace's privacy rule holds for the reply too).
//
// Layout is deterministic: servers in sorted order, each given an equal share
// of the bytes still unspent, so a short server's leftover passes to the
// ones after it; within a server, names in RawTool order until the share is
// spent, then "and N more". A server whose line does not fit even its own
// prefix is skipped, not the end of the listing — one long id sorting first
// must not hide every short one after it — and the skipped are counted at
// the end.
func (s *Surface) missReply() string {
	if len(s.serverIDs) == 0 {
		return "no tool matches this query, and no server is visible to this session."
	}
	var b strings.Builder
	b.WriteString(missHead)
	remaining := MissReplyMaxBytes - len(missHead) - missTailReserve
	omitted := 0
	for i, id := range s.serverIDs {
		share := remaining / (len(s.serverIDs) - i)
		line, ok := missLine(id, s.byServer[id], share)
		if !ok {
			omitted++
			continue
		}
		b.WriteString(line)
		remaining -= len(line)
	}
	switch omitted {
	case 0:
	case 1:
		b.WriteString("and 1 more server.\n")
	default:
		b.WriteString("and " + itoa(omitted) + " more servers.\n")
	}
	b.WriteString(missTail)
	return b.String()
}

// missLine renders one server within budget bytes, newline included. It
// reports false when not even the server's own prefix fits.
func missLine(id string, tools []Tool, budget int) (string, bool) {
	prefix := "- " + id + " (" + itoa(len(tools)) + "): "
	// Held back for ", and N more" — sized for the largest N this server can
	// produce, so the suffix written after the last name always fits.
	reserve := len(", and ") + len(itoa(len(tools))) + len(" more")
	if len(prefix)+reserve+1 > budget {
		return "", false
	}
	var b strings.Builder
	b.WriteString(prefix)
	for j, t := range tools {
		sep := ""
		if j > 0 {
			sep = ", "
		}
		need := len(sep) + len(t.RawTool) + 1 // +1: the newline
		if j < len(tools)-1 {
			need += reserve
		}
		if b.Len()+need > budget {
			if j == 0 {
				// 12 bytes: never more than reserve, whose floor is 12.
				b.WriteString("(not listed)")
			} else {
				b.WriteString(", and " + itoa(len(tools)-j) + " more")
			}
			break
		}
		b.WriteString(sep + t.RawTool)
	}
	b.WriteByte('\n')
	return b.String(), true
}

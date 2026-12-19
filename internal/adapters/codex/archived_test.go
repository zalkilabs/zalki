package codex

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// threadRows is the data of a thread/list answer. Each row has more than the ID,
// as Codex rows do: the adapter must not need or keep the rest.
func threadRows(ids ...string) []any {
	rows := make([]any, 0, len(ids))
	for _, id := range ids {
		rows = append(rows, map[string]any{"id": id, "path": "/private/history/" + id, "preview": "secret preview", "name": "secret title"})
	}
	return rows
}

// listsLike answers thread/list like Codex: the threads of the wanted state that
// are among the included IDs. A thread without a message is in neither list.
func listsLike(active, archived []string) func(map[string]any) codexFakeReply {
	return func(params map[string]any) codexFakeReply {
		wanted := active
		if flag, _ := params["archived"].(bool); flag {
			wanted = archived
		}
		var data []string
		included, _ := params["includedThreadIds"].([]any)
		for _, id := range included {
			if text, _ := id.(string); slices.Contains(wanted, text) {
				data = append(data, text)
			}
		}
		return codexFakeReply{result: map[string]any{"data": threadRows(data...), "nextCursor": nil}}
	}
}

// archivedProfile starts a fake app-server for one profile and returns the
// sessions that live in it: one for each given thread. The fake is made by spec
// from the thread IDs.
func archivedProfile(t *testing.T, threads int, spec func(ids []string) fakeCodex) ([]model.Session, <-chan observedCodex) {
	t.Helper()
	root, listener := listenCodexControl(t)
	t.Cleanup(func() { listener.Close() })
	sessions := make([]model.Session, threads)
	ids := make([]string, threads)
	for i := range sessions {
		ids[i] = model.NewUUID()
		sessions[i] = model.Session{ID: "codex:" + ids[i], Kind: "codex", NativeID: ids[i], NativeConfigDir: root}
	}
	fake := spec(ids)
	fake.Home, fake.Thread = root, ids[0]
	return sessions, serveFakeCodex(t, listener, fake)
}

func waitSeen(calls <-chan observedCodex) observedCodex {
	select {
	case seen := <-calls:
		return seen
	case <-time.After(3 * time.Second):
		return observedCodex{}
	}
}

func askArchived(t *testing.T, sessions []model.Session) map[string]bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	return New(false, "fixture.json").ArchivedChats(ctx, sessions)
}

// A chat is archived when the archived answer names it and the active answer does
// not. A chat in neither list (it has no message) and an active chat are not marked.
// The requests ask for the active threads first and the archived ones last, with
// the same included IDs, all providers and a limit that holds the whole batch;
// nothing is written.
func TestAChatIsArchivedOnlyWhenTheLastAnswerNamesItAndTheFirstDoesNot(t *testing.T) {
	var archivedID, activeID string
	sessions, calls := archivedProfile(t, 3, func(ids []string) fakeCodex {
		archivedID, activeID = ids[0], ids[1]
		return fakeCodex{Version: "0.178.0", ThreadList: listsLike([]string{activeID}, []string{archivedID})}
	})
	got := askArchived(t, sessions)
	if len(got) != 1 || !got["codex:"+archivedID] {
		t.Fatalf("archived = %v, want only the first chat", got)
	}
	seen := waitSeen(calls)
	if want := "initialize,initialized,thread/list,thread/list"; strings.Join(seen.methods, ",") != want || len(seen.forbidden) != 0 {
		t.Fatalf("methods = %v, forbidden = %v, want %s", seen.methods, seen.forbidden, want)
	}
	if len(seen.lists) != 2 {
		t.Fatalf("%d list requests", len(seen.lists))
	}
	for i, flag := range []bool{false, true} {
		params := seen.lists[i]
		included, _ := params["includedThreadIds"].([]any)
		if params["archived"] != flag || len(included) != 3 || params["limit"] != float64(3) {
			t.Fatalf("request %d = %v", i, params)
		}
		providers, ok := params["modelProviders"].([]any)
		if !ok || len(providers) != 0 {
			t.Fatalf("request %d must ask for all providers with an empty list: %v", i, params["modelProviders"])
		}
		if !slices.Equal(included, mustIncluded(seen.lists[0])) {
			t.Fatalf("the two requests ask for different IDs")
		}
	}
}

func mustIncluded(params map[string]any) []any {
	included, _ := params["includedThreadIds"].([]any)
	return included
}

// oddLastAnswer is a server whose first answer is empty and whose last answer has
// the given rows: the chat of the first row would be archived if the rows were fine.
func oddLastAnswer(rows []any) fakeCodex {
	return fakeCodex{Version: "0.178.0", ThreadList: func(p map[string]any) codexFakeReply {
		if flag, _ := p["archived"].(bool); flag {
			return codexFakeReply{result: map[string]any{"data": rows}}
		}
		return codexFakeReply{result: map[string]any{"data": []any{}}}
	}}
}

// Anything that is not one complete, well-formed answer from the same profile and
// a checked version gives no proof.
func TestNoProofFromAnIncompleteOrOddAnswer(t *testing.T) {
	bad := model.NewUUID()
	for _, test := range []struct {
		name string
		spec func(archived string) fakeCodex
	}{
		{"a next page", func(a string) fakeCodex {
			return fakeCodex{Version: "0.178.0", ThreadList: func(p map[string]any) codexFakeReply {
				reply := listsLike(nil, []string{a})(p)
				reply.result.(map[string]any)["nextCursor"] = "more"
				return reply
			}}
		}},
		{"an empty next-page cursor", func(a string) fakeCodex {
			return fakeCodex{Version: "0.178.0", ThreadList: func(p map[string]any) codexFakeReply {
				reply := listsLike(nil, []string{a})(p)
				reply.result.(map[string]any)["nextCursor"] = ""
				return reply
			}}
		}},
		{"no list", func(string) fakeCodex {
			return fakeCodex{Version: "0.178.0", ThreadList: func(map[string]any) codexFakeReply { return codexFakeReply{result: map[string]any{}} }}
		}},
		{"no list in the first answer", func(a string) fakeCodex {
			return fakeCodex{Version: "0.178.0", ThreadList: func(p map[string]any) codexFakeReply {
				if flag, _ := p["archived"].(bool); !flag {
					return codexFakeReply{result: map[string]any{}}
				}
				return listsLike(nil, []string{a})(p)
			}}
		}},
		{"a thread that was not asked for", func(a string) fakeCodex { return oddLastAnswer(threadRows(a, model.NewUUID())) }},
		{"the same thread twice", func(a string) fakeCodex { return oddLastAnswer(threadRows(a, a)) }},
		{"an ID that is not a UUID", func(a string) fakeCodex { return oddLastAnswer(threadRows(a, bad[:8])) }},
		{"a server that ignores the archived filter", func(a string) fakeCodex {
			return fakeCodex{Version: "0.178.0", ThreadList: listsLike([]string{a}, []string{a})}
		}},
		{"an error on the last question", func(a string) fakeCodex {
			return fakeCodex{Version: "0.178.0", ThreadList: func(p map[string]any) codexFakeReply {
				if flag, _ := p["archived"].(bool); flag {
					return codexFakeReply{failure: map[string]any{"code": -32602, "message": "invalid"}}
				}
				return listsLike(nil, []string{a})(p)
			}}
		}},
		{"a server older than the checked version", func(a string) fakeCodex {
			return fakeCodex{Version: "0.177.0", ThreadList: listsLike(nil, []string{a})}
		}},
		{"another profile answers", func(a string) fakeCodex {
			return fakeCodex{Version: "0.178.0", Mode: "home", ThreadList: listsLike(nil, []string{a})}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var archived string
			sessions, _ := archivedProfile(t, 2, func(ids []string) fakeCodex {
				archived = ids[0]
				return test.spec(archived)
			})
			if got := askArchived(t, sessions); len(got) != 0 {
				t.Fatalf("archived = %v, want no proof", got)
			}
		})
	}
}

// The two answers are not one snapshot. A chat that was archived between the two
// requests is marked from the last answer; one that was in the first answer and is
// no longer archived in the last is not marked.
func TestTheOutcomeFollowsTheTwoSamplesInOrder(t *testing.T) {
	for _, test := range []struct {
		name          string
		first, second bool // the chat is named by the active answer, by the archived answer
		want          bool
	}{
		{"archived between the requests", false, true, true},
		{"active in the first answer and archived in the last", true, true, false},
		{"active in the first answer only", true, false, false},
		{"in neither", false, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			sessions, _ := archivedProfile(t, 1, func(ids []string) fakeCodex {
				return fakeCodex{Version: "0.178.0", ThreadList: func(p map[string]any) codexFakeReply {
					flag, _ := p["archived"].(bool)
					named := test.first
					if flag {
						named = test.second
					}
					if named {
						return codexFakeReply{result: map[string]any{"data": threadRows(ids[0])}}
					}
					return codexFakeReply{result: map[string]any{"data": []any{}}}
				}}
			})
			if got := askArchived(t, sessions)[sessions[0].ID]; got != test.want {
				t.Fatalf("marked = %v, want %v", got, test.want)
			}
		})
	}
}

// More than 100 chats go in batches. A bad answer for one batch leaves out only
// the chats of that batch.
func TestOneBadBatchLeavesOutOnlyItsOwnChats(t *testing.T) {
	var all []string
	sessions, calls := archivedProfile(t, 250, func(ids []string) fakeCodex {
		all = ids
		return fakeCodex{Version: "0.178.0", ThreadList: func(p map[string]any) codexFakeReply {
			included, _ := p["includedThreadIds"].([]any)
			if slices.Contains(included, any(slices.Sorted(slices.Values(all))[150])) { // a thread of the second batch
				return codexFakeReply{result: map[string]any{"data": []any{}, "nextCursor": "more"}}
			}
			return listsLike(nil, all)(p)
		}}
	})
	got := askArchived(t, sessions)
	if len(got) != 150 {
		t.Fatalf("%d chats are marked, want the 150 of the two good batches", len(got))
	}
	sorted := slices.Sorted(slices.Values(all))
	for i, id := range sorted {
		if marked := got["codex:"+id]; marked != (i < 100 || i >= 200) {
			t.Fatalf("chat %d marked = %v", i, marked)
		}
	}
	seen := waitSeen(calls)
	for _, flag := range seen.lists {
		if n := len(mustIncluded(flag)); n > 100 {
			t.Fatalf("a request holds %d IDs", n)
		}
	}
	if len(seen.lists) != 5 { // batch 1: two requests, batch 2: one failing request, batch 3: two requests
		t.Fatalf("%d list requests, want 5", len(seen.lists))
	}
}

// Only checked IDs are asked: a session without a valid thread ID is not part of
// a request, and with none at all there is no connection. Two sessions of one
// thread are asked once and marked together.
func TestOnlyCheckedIDsAreAskedOnceEach(t *testing.T) {
	sessions, calls := archivedProfile(t, 2, func(ids []string) fakeCodex {
		return fakeCodex{Version: "0.178.0", ThreadList: listsLike(nil, ids[:1])}
	})
	twin := sessions[0]
	twin.ID = "codex:" + model.NewUUID()
	twin.NativeID = strings.ToUpper(twin.NativeID)
	invalid := sessions[1]
	invalid.ID, invalid.NativeID = "codex:"+model.NewUUID(), "not-an-id"
	got := askArchived(t, []model.Session{sessions[0], twin, invalid, sessions[1]})
	if !got[sessions[0].ID] || !got[twin.ID] || got[invalid.ID] || got[sessions[1].ID] || len(got) != 2 {
		t.Fatalf("archived = %v", got)
	}
	seen := waitSeen(calls)
	for _, params := range seen.lists {
		if n := len(mustIncluded(params)); n != 2 {
			t.Fatalf("a request holds %d IDs, want the 2 different valid threads", n)
		}
	}
	only := invalid
	only.NativeConfigDir = sessions[0].NativeConfigDir
	if got := askArchived(t, []model.Session{only}); len(got) != 0 {
		t.Fatalf("archived = %v", got)
	}
}

// With the time already over nothing is asked.
func TestNoArchivedQuestionAfterTheTimeIsOver(t *testing.T) {
	var asked atomic.Int32
	sessions, _ := archivedProfile(t, 1, func(ids []string) fakeCodex {
		return fakeCodex{Version: "0.178.0", BeforeResponse: func(string) { asked.Add(1) }, ThreadList: listsLike(nil, ids)}
	})
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if got := New(false, "fixture.json").ArchivedChats(gone, sessions); len(got) != 0 {
		t.Fatalf("archived = %v", got)
	}
	time.Sleep(100 * time.Millisecond)
	if asked.Load() != 0 {
		t.Fatalf("%d questions were sent", asked.Load())
	}
}

// The queue fallback does not matter for this fact: it is not about waking.
func TestTheQueueFallbackDoesNotChangeTheArchivedAnswer(t *testing.T) {
	sessions, _ := archivedProfile(t, 1, func(ids []string) fakeCodex {
		return fakeCodex{Version: "0.178.0", ThreadList: listsLike(nil, ids)}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if got := New(true, "fixture.json").ArchivedChats(ctx, sessions); !got[sessions[0].ID] {
		t.Fatalf("archived = %v", got)
	}
}

// Profiles are asked together, and the cap of four is the same one as for the
// loaded question: it is one pool.
func TestArchivedProfilesAreAskedTogetherButNotMoreThanFour(t *testing.T) {
	var inFlight, most atomic.Int32
	slow := func(method string) {
		if method != "thread/list" {
			return
		}
		now := inFlight.Add(1)
		defer inFlight.Add(-1)
		for seen := most.Load(); now > seen && !most.CompareAndSwap(seen, now); seen = most.Load() {
		}
		time.Sleep(150 * time.Millisecond)
	}
	sessions := make([]model.Session, 0, 8)
	for range 8 {
		one, _ := archivedProfile(t, 1, func(ids []string) fakeCodex {
			return fakeCodex{Version: "0.178.0", BeforeResponse: slow, ThreadList: listsLike(nil, ids)}
		})
		sessions = append(sessions, one...)
	}
	if got := askArchived(t, sessions); len(got) != 8 {
		t.Fatalf("archived = %d chats, want 8", len(got))
	}
	if most.Load() < 2 || most.Load() > maxLoadedProfiles {
		t.Fatalf("%d profiles were asked at the same time, want 2..%d", most.Load(), maxLoadedProfiles)
	}
}

// An answer that is complete only after the time is over is not used. The context
// says "time is over" after the last answer came in; its channel never closes.
func TestAnArchivedAnswerThatCompletesAfterTheTimeIsOverIsNotUsed(t *testing.T) {
	var over atomic.Bool
	var requests atomic.Int32
	sessions, _ := archivedProfile(t, 1, func(ids []string) fakeCodex {
		return fakeCodex{Version: "0.178.0", ThreadList: listsLike(nil, ids), BeforeResponse: func(method string) {
			if method == "thread/list" && requests.Add(1) == 2 {
				over.Store(true)
			}
		}}
	})
	ctx := timeEndsAfter{Context: t.Context(), over: &over}
	if got := New(false, "fixture.json").ArchivedChats(ctx, sessions); len(got) != 0 {
		t.Fatalf("archived = %v, want none", got)
	}
}

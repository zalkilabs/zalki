package bus

import (
	"slices"

	"github.com/zalkilabs/zalki/internal/model"
)

// ChatList is what the list command shows, from one locked read.
type ChatList struct {
	Sessions []model.Session
	// Aliases are, for each listed chat ID, every other name that reaches it: the
	// names the owner gave and the names of replacements, without the name the row
	// shows, sorted. A chat without such a name has no entry.
	Aliases map[string][]string
	// Skipped is how many session records could not be read.
	Skipped int
	// UnreadNames is how many name or replacement records could not be read. A name in
	// one of them would reach a chat, so the aliases may be incomplete.
	UnreadNames int
}

// ListWithAliases is ListWithWarnings with the other names of each listed chat.
func (s Store) ListWithAliases() (ChatList, error) {
	var list ChatList
	err := s.readLocked(func() error {
		var err error
		if list.Sessions, list.Skipped, err = s.sessionsWithWarnings(); err != nil {
			return err
		}
		list.Aliases, list.UnreadNames = aliasesOf(s, list.Sessions)
		return nil
	})
	return list, err
}

// aliasesOf is a plain function, so the Store gains no method. It uses the names that
// nameHolders uses to route, so a name listed here is a name that reaches the chat.
func aliasesOf(s Store, sessions []model.Session) (map[string][]string, int) {
	shown := make(map[string]string, len(sessions))
	for _, v := range sessions {
		shown[v.ID] = v.Name
	}
	aliases := map[string][]string{}
	routed, unread := routedNamesRead(s)
	for _, r := range routed {
		if name, listed := shown[r.id]; listed && r.name != name {
			aliases[r.id] = append(aliases[r.id], r.name)
		}
	}
	for id, names := range aliases {
		slices.Sort(names)
		aliases[id] = slices.Compact(names)
	}
	return aliases, unread
}

package main

import "errors"

// errNotifyInvalid is the state file that was read and is not a valid record.
var errNotifyInvalid = errors.New("the notification state file is not valid")

const (
	noteNotifyUnreadable      = "Zalki notifications are paused: cannot read %s. Plugins are not affected."
	noteNotifyUnreadableStart = "Zalki notifications are paused: cannot read "
	fixNotifyUnreadable       = "do not delete it; make it and its folder private to you, so that you can read them, then run zalki doctor again"
)

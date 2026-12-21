// Package model defines the shared normalized observation projection for
// exported chat histories. Format readers are responsible for populating it.
package model

type Message struct {
	NodeID, MessageID, Role, Text string
	TimestampMS                   int64
	TimeKnown, Selected           bool
	Ordinal                       int64
	Unsupported                   int
}

type Conversation struct {
	ID, Title, CurrentNode string
	Messages               []Message
	Branches               int
	Skipped                string
}

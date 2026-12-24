package kql

// A sequence of events is written with scan, one step for each event, and read
// back from exactly this text: the columns and step names below are the
// writer's own (learn.microsoft.com/kusto/query/scan-operator).
const (
	seqKey    = "seq_key"    // the keys as one value, for partition
	seqID     = "seq_id"     // the match
	seqStep   = "seq_step"   // the last step the match reached
	seqEvents = "seq_events" // the events of the match
	seqPrefix = "s"          // the name of step n is s<n>
	seqRun    = "_run"       // and ends so where it repeats the step before (with runs)
)

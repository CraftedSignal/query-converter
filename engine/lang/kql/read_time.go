package kql

// eventTimeNames are the columns that hold the time of the event in Microsoft
// Sentinel and Defender XDR tables.
var eventTimeNames = []string{"TimeGenerated", "Timestamp"}

// timeNames are the event-time columns of this query: a name bound by let
// means the binding.
func (r *reader) timeNames() []string {
	var out []string
	for _, name := range eventTimeNames {
		if r.lets[name] == nil {
			out = append(out, name)
		}
	}
	return out
}

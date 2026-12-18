package converter

import (
	"strconv"
	"strings"
)

const assignmentSnapshot = "snapshot"

// One original destination holds the complete tuple. All RHS expressions read
// the input row before that first write; restore the holder only after every
// other destination has extracted its own native typed value. No helper field
// can overwrite an unknown input column, even with an open source schema.
func emitAssignmentSnapshot(stage queryStage) string {
	holder := quotedField(stage.assignments[0].field, "spl")
	args := make([]string, 0, len(stage.assignments))
	for _, a := range stage.assignments {
		args = append(args, emitScalar(a.value, "spl"))
	}
	var out strings.Builder
	out.WriteString(" | eval " + holder + "=json_array(" + strings.Join(args, ", ") + ")")
	for i, a := range stage.assignments {
		if i == 0 {
			continue
		}
		out.WriteString(" | eval " + quotedField(a.field, "spl") + "=json_extract(" + holder + ", " + quoted("{"+strconv.Itoa(i)+"}") + ")")
	}
	out.WriteString(" | eval " + holder + "=json_extract(" + holder + ", \"{0}\")")
	return out.String()
}

// Called only after bounded native-plan validation, on the immutable rendered
// plan. A compatibility notice belongs to actual tuple output, not native text.
func usesAssignmentSnapshot(p parsedSource) bool {
	for _, s := range p.stages {
		if s.assignmentPolicy == assignmentSnapshot {
			return true
		}
		for _, b := range s.branches {
			if usesAssignmentSnapshot(b) {
				return true
			}
		}
	}
	return false
}

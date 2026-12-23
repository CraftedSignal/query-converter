package converter

import (
	"fmt"
	"slices"
	"strings"
)

// Kusto UNION outer separates columns with the same name but different types;
// SPL union/append combine them under one name. Authored scalar bindings can
// force this difference even when an external table schema is unknown.
// https://learn.microsoft.com/en-us/kusto/query/union-operator
// Integer KQL literals are long; decimal/scientific literals are real.
// https://learn.microsoft.com/en-us/kusto/query/scalar-data-types/real
type unionColumnType struct {
	value    string
	observed map[string]bool
}

type unionColumnTypes map[string]unionColumnType

func knownUnionColumnType(value string) unionColumnType {
	return unionColumnType{value: value, observed: map[string]bool{value: true}}
}

func numericUnionColumnType(value string) bool {
	return value == "number" || value == "long" || value == "real"
}

func unionNumericResultType(a, b string) string {
	if a == "long" && b == "long" {
		return "long"
	}
	if (a == "long" || a == "real") && (b == "long" || b == "real") {
		return "real"
	}
	if numericUnionColumnType(a) && numericUnionColumnType(b) {
		return "number"
	}
	return ""
}

func unionNumericUnaryType(input unionColumnType) unionColumnType {
	result := unionColumnType{observed: map[string]bool{}}
	if numericUnionColumnType(input.value) {
		result.value = input.value
	}
	for value := range input.observed {
		if numericUnionColumnType(value) {
			result.observed[value] = true
		}
	}
	return result
}

func unionNumericBinaryType(a, b unionColumnType) unionColumnType {
	result := unionColumnType{value: unionNumericResultType(a.value, b.value), observed: map[string]bool{}}
	for left := range a.observed {
		for right := range b.observed {
			if value := unionNumericResultType(left, right); value != "" {
				result.observed[value] = true
			}
		}
	}
	return result
}

func unionScalarType(x *scalarExpr, fields unionColumnTypes) unionColumnType {
	if x == nil || x.valueType.kind == "invalid" {
		return unionColumnType{}
	}
	switch x.kind {
	case "number":
		if strings.ContainsAny(x.text, ".eE") {
			return knownUnionColumnType("real")
		}
		return knownUnionColumnType("long")
	case "string", "bool":
		return knownUnionColumnType(x.kind)
	case "field":
		if fact, ok := fields[x.text]; ok {
			return fact
		}
	case "unary":
		if len(x.args) == 1 {
			fact := unionNumericUnaryType(unionScalarType(x.args[0], fields))
			if fact.value != "" || len(fact.observed) != 0 {
				return fact
			}
		}
	case "binary":
		if len(x.args) == 2 && (x.text == "+" || x.text == "-" || x.text == "*") {
			fact := unionNumericBinaryType(unionScalarType(x.args[0], fields), unionScalarType(x.args[1], fields))
			if fact.value != "" || len(fact.observed) != 0 {
				return fact
			}
		}
	case "call":
		if len(x.args) == 1 {
			switch x.text {
			case "length":
				return knownUnionColumnType("long")
			case "abs", "ceil", "floor":
				fact := unionNumericUnaryType(unionScalarType(x.args[0], fields))
				if x.text == "floor" && x.roundToType == "real" {
					fact = unionNumericBinaryType(fact, knownUnionColumnType("real"))
				}
				if fact.value != "" || len(fact.observed) != 0 {
					return fact
				}
			}
		}
	}
	// The existing scalar contract proves a value family, but generic numeric
	// facts cannot distinguish long from real. An untyped input stays unknown.
	switch x.valueType.kind {
	case "string", "bool", "number":
		return knownUnionColumnType(x.valueType.kind)
	}
	return unionColumnType{}
}

func incompatibleUnionTypes(a, b string) bool {
	if a == b {
		return false
	}
	if numericUnionColumnType(a) && numericUnionColumnType(b) {
		return a != "number" && b != "number"
	}
	return true
}

func mergeUnionColumnTypes(inputs []unionColumnTypes) (unionColumnTypes, error) {
	result := unionColumnTypes{}
	names := []string{}
	for _, input := range inputs {
		for name := range input {
			if _, ok := result[name]; !ok {
				names = append(names, name)
				result[name] = unionColumnType{}
			}
		}
	}
	slices.Sort(names)
	for _, name := range names {
		fact := unionColumnType{value: inputs[0][name].value, observed: map[string]bool{}}
		for _, input := range inputs {
			other := input[name]
			if other.value != fact.value {
				fact.value = ""
			}
			for value := range other.observed {
				fact.observed[value] = true
			}
		}
		types := []string{}
		for value := range fact.observed {
			types = append(types, value)
		}
		slices.Sort(types)
		for i, a := range types {
			for _, b := range types[i+1:] {
				if incompatibleUnionTypes(a, b) {
					return nil, fmt.Errorf("UNION column %q has proven incompatible types %s and %s. KQL outer UNION creates type-suffixed columns while SPL combines their values; an explicit type/schema mapping is required.", name, a, b)
				}
			}
		}
		// Keep branch witnesses across a later UNION without promoting an
		// unknown input to a definite type for subsequent scalar calculations.
		result[name] = fact
	}
	return result, nil
}

func queryUnionColumnTypes(p parsedSource) (unionColumnTypes, error) {
	return queryColumnTypes(p, nil, nil, nil)
}

func queryColumnTypes(p parsedSource, checkFilter func(*filter, unionColumnTypes) error, checkAggregate func(queryStage, unionColumnTypes) error, chargeMerge func([]unionColumnTypes) error) (unionColumnTypes, error) {
	fields := unionColumnTypes{}
	for i, stage := range p.stages {
		switch stage.kind {
		case "filter":
			if checkFilter != nil {
				if err := checkFilter(stage.expression, fields); err != nil {
					return nil, err
				}
			}
		case "assign", "rename":
			outputs := unionColumnTypes{}
			for _, assignment := range stage.assignments {
				outputs[assignment.field] = unionScalarType(assignment.value, fields)
			}
			if stage.kind == "rename" {
				for _, assignment := range stage.assignments {
					delete(fields, assignment.value.text)
				}
			}
			for name, fact := range outputs {
				fields[name] = fact
			}
		case "project":
			projected := unionColumnTypes{}
			for _, name := range stage.fields {
				projected[name] = fields[name]
			}
			fields = projected
		case "drop":
			for _, name := range stage.fields {
				delete(fields, name)
			}
		case "aggregate":
			if checkAggregate != nil {
				if err := checkAggregate(stage, fields); err != nil {
					return nil, err
				}
			}
			aggregated := unionColumnTypes{}
			for _, name := range stage.fields {
				aggregated[name] = fields[name]
			}
			for _, metric := range stage.aggregates {
				fact := fields[metric.field]
				switch metric.function {
				case "count":
					fact = knownUnionColumnType("long")
				case "sum", "avg":
					// These aggregates are numeric; unknown input types do not
					// establish an exact integer/real result type here.
					fact = knownUnionColumnType("number")
				}
				aggregated[metric.column] = fact
			}
			fields = aggregated
		case "union", "append", "join":
			inputs := []unionColumnTypes{fields}
			for _, branch := range stage.branches {
				facts, err := queryColumnTypes(branch, checkFilter, checkAggregate, chargeMerge)
				if err != nil {
					return nil, err
				}
				inputs = append(inputs, facts)
			}
			if stage.kind != "join" {
				if chargeMerge != nil {
					if err := chargeMerge(inputs); err != nil {
						return nil, err
					}
				}
				var err error
				fields, err = mergeUnionColumnTypes(inputs)
				if err != nil {
					return nil, err
				}
				continue
			}
			// Reuse the established closed-schema collision contract. Unknown
			// join outputs must not acquire fabricated type facts.
			if len(inputs) != 2 || validateJoinShape(parsedSource{selector: p.selector, stages: p.stages[:i]}, stage) != nil {
				fields = unionColumnTypes{}
				continue
			}
			for name, fact := range inputs[1] {
				if !slices.Contains(stage.fields, name) {
					fields[name] = fact
				} else if stage.keepRightKeys {
					fields[name+"1"] = fact
				}
			}
		}
	}
	return fields, nil
}

func validateUnionTypes(p parsedSource, target string) error {
	if (target != "kql" && target != "spl") || p.selector.kind == target {
		return nil
	}
	_, err := queryUnionColumnTypes(p)
	return err
}

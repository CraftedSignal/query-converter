module github.com/craftedsignal/query-converter/server

go 1.27.5

require (
	github.com/craftedsignal/query-converter/engine v0.0.0
	golang.org/x/oauth2 v0.38.0
)

require (
	cloud.google.com/go/compute/metadata v0.10.0 // indirect
	github.com/antlr4-go/antlr/v4 v4.13.1 // indirect
	github.com/craftedsignal/eql-parser v0.3.29-0.20261229002025-e8646c1684c5 // indirect
	github.com/craftedsignal/fql-parser v0.2.1-0.20261213003410-921960bf1f1b // indirect
	github.com/craftedsignal/kql-parser v0.19.2-0.20261229162852-b055d26de73f // indirect
	github.com/craftedsignal/leql-parser v0.8.5-0.20261228233027-d32ce6beccd2 // indirect
	github.com/craftedsignal/sigma-parser v0.11.0 // indirect
	github.com/craftedsignal/spl-parser v0.24.1-0.20261229055415-6668c63de03a // indirect
	golang.org/x/exp v0.0.0-20260709172345-9ea1abe57597 // indirect
	golang.org/x/sys v0.51.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/craftedsignal/query-converter/engine => ../engine

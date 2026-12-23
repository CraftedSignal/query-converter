module github.com/craftedsignal/query-converter/server

go 1.27.5

require (
	github.com/craftedsignal/query-converter/engine v0.0.0
	golang.org/x/oauth2 v0.38.0
)

require (
	cloud.google.com/go/compute/metadata v0.10.0 // indirect
	github.com/antlr4-go/antlr/v4 v4.13.1 // indirect
	github.com/craftedsignal/eql-parser v0.3.28-0.20261213062410-7337b67c01b0 // indirect
	github.com/craftedsignal/fql-parser v0.2.1-0.20261213003410-921960bf1f1b // indirect
	github.com/craftedsignal/kql-parser v0.12.4-0.20261213101016-a3eb57d79cd1 // indirect
	github.com/craftedsignal/leql-parser v0.8.4-0.20261213065547-10fbb8bd2fd2 // indirect
	github.com/craftedsignal/sigma-parser v0.9.2-0.20261213074006-d34e2d836cc5 // indirect
	github.com/craftedsignal/spl-parser v0.19.1-0.20261218094834-f1ed4849ba8b // indirect
	golang.org/x/exp v0.0.0-20260709172345-9ea1abe57597 // indirect
	golang.org/x/sys v0.46.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/craftedsignal/query-converter/engine => ../engine

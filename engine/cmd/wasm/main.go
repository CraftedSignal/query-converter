//go:build js && wasm

package main

import (
	"syscall/js"

	converter "github.com/craftedsignal/query-converter/engine"
)

func main() {
	convert := js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) != 1 || args[0].Type() != js.TypeString {
			return converter.ConvertJSON("invalid request")
		}
		return converter.ConvertJSON(args[0].String())
	})
	js.Global().Set("convertQuery", convert)
	js.Global().Set("queryConverterReady", true)
	select {}
}

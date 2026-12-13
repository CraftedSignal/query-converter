package converter

import "runtime/debug"

func versions() map[string]string {
	info, _ := debug.ReadBuildInfo()
	return versionsFromBuildInfo(info)
}

// Go embeds the module versions actually linked into native and WASM builds.
// Reporting them directly keeps dependency updates and report provenance in
// sync, without a second manually maintained list of commit hashes.
func versionsFromBuildInfo(info *debug.BuildInfo) map[string]string {
	reported := map[string]string{
		"eql": "unknown", "fql": "unknown", "kql": "unknown",
		"leql": "unknown", "sigma": "unknown", "spl": "unknown",
	}
	if info == nil {
		return reported
	}
	for language := range reported {
		path := "github.com/craftedsignal/" + language + "-parser"
		for _, dependency := range info.Deps {
			if dependency == nil || dependency.Path != path {
				continue
			}
			if dependency.Replace != nil {
				dependency = dependency.Replace
			}
			version := dependency.Version
			if version == "" {
				version = "(devel)"
			}
			reported[language] = version
			break
		}
	}
	return reported
}

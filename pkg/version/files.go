package version

import "fmt"

// Files is how many migration files of a product a release has, in rqlite and in the trace store.
type Files struct{ RQLite, ClickHouse int }

// Released names, by minor release, the files of each product, as the tags of that release hold them. The upgrade job
// judges a database by it, so the release that follows a minor release needs its line: without it the job refuses. The
// newest line is of the release that is being made: a new file of a product changes it, or begins the line of the next
// minor release. A product that has no file yet stands with zeros in the newest line, so that its first file is not
// forgotten: that file moves it to the line of its release.
var Released = map[string]map[string]Files{
	"0.3": {"odin": {2, 1}, "heimdall": {3, 0}, "huginn": {4, 3}, "saga": {1, 3}},
	"0.4": {"odin": {2, 1}, "heimdall": {4, 0}, "huginn": {4, 3}, "saga": {5, 9}, "muninn": {4, 0}},
	"0.5": {"odin": {2, 1}, "heimdall": {4, 0}, "huginn": {4, 3}, "saga": {6, 11}, "muninn": {8, 0}},
	"0.6": {"odin": {3, 1}, "heimdall": {5, 0}, "huginn": {4, 3}, "saga": {6, 11}, "muninn": {8, 0}},
	"0.7": {"odin": {4, 1}, "heimdall": {8, 0}, "huginn": {5, 3}, "saga": {9, 12}, "muninn": {9, 0}},
	"0.8": {"odin": {4, 1}, "heimdall": {13, 0}, "huginn": {6, 5}, "saga": {9, 12}, "muninn": {9, 0}, "mimir": {0, 0}},
	"0.9": {"odin": {5, 2}, "heimdall": {13, 0}, "huginn": {6, 5}, "saga": {9, 12}, "muninn": {9, 0}, "mimir": {0, 0}},
}

// Minor is a release without its patch, "0.4", or "" when it is not a release.
func Minor(release string) string {
	v, err := Parse(release)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d.%d", v.Major, v.Minor)
}

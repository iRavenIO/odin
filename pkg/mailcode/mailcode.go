// Package mailcode holds the closed lists of codes that a mail of Odin turns into words. A product that sends such a
// mail tests against them, so that it never sends a code the mail service drops.
package mailcode

// DagrOutcomes are how a run that Dagr started ends. The mail dagr/run_ended takes one as "outcome".
var DagrOutcomes = []string{"completed", "failed", "stopped", "ceiling", "ceiling_shared", "no_ceiling", "unknown"}

// DagrReasons are why a time did not start and why a schedule is on hold. The mails dagr/not_started and
// dagr/schedule_held take one as "reason".
var DagrReasons = []string{"no_keeper", "owner_away", "failing", "not_starting", "no_ceiling", "changed", "restored", "late",
	"key_service", "runs_a_day", "day_bound", "no_bound", "no_room", "refused", "confirm_due"}

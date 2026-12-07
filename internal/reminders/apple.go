package reminders

import (
	"errors"
	"fmt"
	"github.com/aeon022/missionctl-core/applescript"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/aeon022/taskctl/internal/models"
	"github.com/google/uuid"
)

// swiftScript fetches all reminders via EventKit.
// Usage: swift fetch_reminders.swift [LIST_NAME]  (omit LIST_NAME for all lists)
const swiftScript = `#!/usr/bin/swift
import EventKit
import Foundation

let args = CommandLine.arguments
let filterList = args.count > 1 ? args[1] : ""

let store = EKEventStore()
let sema = DispatchSemaphore(value: 0)

store.requestFullAccessToReminders { granted, _ in
    guard granted else { fputs("Reminders access denied\n", stderr); sema.signal(); return }

    let cals = store.calendars(for: .reminder).filter { cal in
        filterList.isEmpty || cal.title == filterList
    }
    let pred = store.predicateForReminders(in: cals)

    store.fetchReminders(matching: pred) { reminders in
        let iso = ISO8601DateFormatter()
        iso.formatOptions = [.withInternetDateTime]

        for r in reminders ?? [] {
            let title     = r.title ?? ""
            let list      = r.calendar?.title ?? ""
            let notes     = r.notes ?? ""
            let done      = r.isCompleted ? "1" : "0"
            let uid       = r.calendarItemExternalIdentifier ?? ""
            let priority  = r.priority
            let url       = r.url?.absoluteString ?? ""

            var dueStr = ""
            if let dc = r.dueDateComponents,
               let yr = dc.year, let mo = dc.month, let dy = dc.day {
                let hr = dc.hour ?? 0
                let mn = dc.minute ?? 0
                dueStr = String(format: "%04d-%02d-%02dT%02d:%02d:00", yr, mo, dy, hr, mn)
            }

            var completedStr = ""
            if r.isCompleted, let cd = r.completionDate {
                completedStr = iso.string(from: cd)
            }

            print("TITLE:\(title)\nLIST:\(list)\nNOTES:\(notes)\nURL:\(url)\nDONE:\(done)\nUID:\(uid)\nDUE:\(dueStr)\nPRIORITY:\(priority)\nCOMPLETED:\(completedStr)\n---TASK---")
        }
        sema.signal()
    }
}
sema.wait()
`

func scriptPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "taskctl", "fetch_reminders.swift")
}

func ensureScript() (string, error) {
	p := scriptPath()
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return "", err
	}
	existing, _ := os.ReadFile(p)
	if string(existing) != swiftScript {
		if err := os.WriteFile(p, []byte(swiftScript), 0644); err != nil {
			return "", err
		}
	}
	return p, nil
}

// FetchTasks returns all reminders, optionally filtered by list name.
func FetchTasks(listName string) ([]models.Task, error) {
	if _, err := exec.LookPath("swift"); err == nil {
		return fetchViaEventKit(listName)
	}
	return fetchViaAppleScript(listName)
}

func fetchViaEventKit(listName string) ([]models.Task, error) {
	script, err := ensureScript()
	if err != nil {
		return fetchViaAppleScript(listName)
	}
	args := []string{script}
	if listName != "" {
		args = append(args, listName)
	}
	cmd := exec.Command("swift", args...)
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("swift: %s", string(exitErr.Stderr))
		}
		return nil, err
	}
	return parseTasks(strings.TrimSpace(string(out))), nil
}

// ListLists returns all reminder list names (without account info).
func ListLists() ([]string, error) {
	entries, err := ListListsWithAccounts()
	if err != nil {
		return nil, err
	}
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Name
	}
	return out, nil
}

// ListListsWithAccounts returns all reminder lists with their account names
// and, where the user picked a custom color in Reminders.app, its hex color.
func ListListsWithAccounts() ([]models.ListEntry, error) {
	script := `
tell application "Reminders"
	set output to ""
	repeat with a in accounts
		set aName to name of a
		repeat with l in lists of a
			set lColor to ""
			try
				if color of l is not missing value then set lColor to color of l
			end try
			set output to output & (name of l) & "|" & aName & "|" & lColor & linefeed
		end repeat
	end repeat
	return output
end tell`
	out, err := applescript.Run(script)
	if err != nil {
		return nil, err
	}
	var entries []models.ListEntry
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 3)
		e := models.ListEntry{Name: strings.TrimSpace(parts[0])}
		if len(parts) >= 2 {
			e.Account = strings.TrimSpace(parts[1])
		}
		if len(parts) >= 3 {
			e.Color = strings.TrimSpace(parts[2])
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// createReminderScript creates one reminder via EventKit, including its
// native url field. AppleScript's `set url of reminder` fails with -10006
// ("can't set that property") on this Reminders version — confirmed by
// direct testing — even though EventKit reads and writes r.url just fine.
// Args: <list> <title> <due-iso-or-empty> <notes> <url> <priority>
const createReminderScript = `#!/usr/bin/swift
import EventKit
import Foundation

let args = CommandLine.arguments
guard args.count >= 7 else {
    fputs("usage: create_reminder.swift <list> <title> <due-iso> <notes> <url> <priority>\n", stderr)
    exit(1)
}
let listName = args[1]
let title    = args[2]
let dueISO   = args[3]
let notes    = args[4]
let urlStr   = args[5]
let priority = Int(args[6]) ?? 0

let store = EKEventStore()
let sema = DispatchSemaphore(value: 0)
var exitCode: Int32 = 0

store.requestFullAccessToReminders { granted, err in
    guard granted else {
        fputs("Reminders access denied: \(String(describing: err))\n", stderr)
        exitCode = 1
        sema.signal()
        return
    }
    guard let cal = store.calendars(for: .reminder).first(where: { $0.title == listName }) else {
        fputs("list not found: \(listName)\n", stderr)
        exitCode = 1
        sema.signal()
        return
    }

    let r = EKReminder(eventStore: store)
    r.title = title
    r.calendar = cal
    if !notes.isEmpty { r.notes = notes }
    if !urlStr.isEmpty { r.url = URL(string: urlStr) }
    if priority > 0 { r.priority = priority }

    if !dueISO.isEmpty {
        let df = DateFormatter()
        df.dateFormat = "yyyy-MM-dd'T'HH:mm:ss"
        df.timeZone = TimeZone.current
        if let d = df.date(from: dueISO) {
            r.dueDateComponents = Calendar.current.dateComponents([.year, .month, .day, .hour, .minute], from: d)
        }
    }

    do {
        try store.save(r, commit: true)
        print("OK")
    } catch {
        fputs("save error: \(error)\n", stderr)
        exitCode = 1
    }
    sema.signal()
}
sema.wait()
exit(exitCode)
`

func createScriptPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "taskctl", "create_reminder.swift")
}

func ensureCreateScript() (string, error) {
	p := createScriptPath()
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return "", err
	}
	existing, _ := os.ReadFile(p)
	if string(existing) != createReminderScript {
		if err := os.WriteFile(p, []byte(createReminderScript), 0644); err != nil {
			return "", err
		}
	}
	return p, nil
}

// ErrNotFound means no open reminder with that title exists in the list.
var ErrNotFound = errors.New("no open reminder with that title in this list")

// CreateTask, CompleteTask and DeleteTask are the provider writes. They are
// variables so tests can swap them and never touch the real Reminders app.
var (
	CreateTask   = createTask
	CompleteTask = completeTask
	DeleteTask   = deleteTask
)

// createTask creates a new reminder in Apple Reminders, preferring EventKit
// so the url field actually survives the round trip (see createReminderScript).
func createTask(t *models.Task) error {
	if _, err := exec.LookPath("swift"); err == nil {
		if script, err := ensureCreateScript(); err == nil {
			return createViaEventKit(script, t)
		}
	}
	return createViaAppleScript(t)
}

func createViaEventKit(script string, t *models.Task) error {
	listName := t.List
	if listName == "" {
		listName = DefaultList()
	}
	due := ""
	if t.DueDate != nil {
		due = t.DueDate.Format("2006-01-02T15:04:05")
	}
	cmd := exec.Command("swift", script, listName, t.Title, due, t.Notes, t.URL, fmt.Sprintf("%d", t.Priority))
	if err := cmd.Run(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return fmt.Errorf("swift: %s", string(exitErr.Stderr))
		}
		return err
	}
	return nil
}

func createViaAppleScript(t *models.Task) error {
	listName := t.List
	if listName == "" {
		listName = DefaultList()
	}
	dueLine := ""
	if t.DueDate != nil {
		iso := t.DueDate.Format("2006-01-02T15:04:05")
		dueLine = fmt.Sprintf(`set due date of newTask to (current date) + ((do shell script "date -jf '%%Y-%%m-%%dT%%H:%%M:%%S' '%s' '+%%s'") as integer - (do shell script "date '+%%s'") as integer)`, iso)
	}
	notesLine := ""
	if t.Notes != "" {
		notesLine = fmt.Sprintf(`set body of newTask to "%s"`, applescript.Escape(t.Notes))
	}
	prioLine := ""
	if t.Priority > 0 {
		prioLine = fmt.Sprintf(`set priority of newTask to %d`, t.Priority)
	}
	// url intentionally omitted: AppleScript can't set it (-10006). This
	// path only runs when swift is unavailable, so a URL entered here
	// silently won't reach Apple — CreateTask prefers EventKit for exactly
	// this reason.
	script := fmt.Sprintf(`
tell application "Reminders"
	set theList to list "%s"
	set newTask to make new reminder in theList with properties {name:"%s"}
	%s
	%s
	%s
end tell
`, applescript.Escape(listName), applescript.Escape(t.Title), dueLine, notesLine, prioLine)
	_, err := applescript.Run(script)
	return err
}

// completeTask marks a reminder as completed, searching all accounts.
func completeTask(t *models.Task) error {
	listName := t.List
	if listName == "" {
		listName = DefaultList()
	}
	script := fmt.Sprintf(`
tell application "Reminders"
	repeat with a in accounts
		try
			set theList to list "%s" of a
			set matchedTasks to (reminders in theList whose name is "%s" and completed is false)
			if (count of matchedTasks) > 0 then
				set completed of item 1 of matchedTasks to true
				return "ok"
			end if
		end try
	end repeat
end tell
return "missing"
`, applescript.Escape(listName), applescript.Escape(t.Title))
	out, err := applescript.Run(script)
	if err == nil && strings.TrimSpace(out) != "ok" {
		return ErrNotFound
	}
	return err
}

// UncompleteTask marks a reminder as not completed, searching all accounts.
func UncompleteTask(t *models.Task) error {
	listName := t.List
	if listName == "" {
		listName = DefaultList()
	}
	script := fmt.Sprintf(`
tell application "Reminders"
	repeat with a in accounts
		try
			set theList to list "%s" of a
			set matchedTasks to (reminders in theList whose name is "%s" and completed is true)
			if (count of matchedTasks) > 0 then
				set completed of item 1 of matchedTasks to false
				return
			end if
		end try
	end repeat
end tell
`, applescript.Escape(listName), applescript.Escape(t.Title))
	_, err := applescript.Run(script)
	return err
}

// PostponeTask updates the due date of a reminder, searching all accounts.
func PostponeTask(t *models.Task, newDue time.Time) error {
	listName := t.List
	if listName == "" {
		listName = DefaultList()
	}
	iso := newDue.Format("2006-01-02T15:04:05")
	script := fmt.Sprintf(`
set newDate to (current date) + ((do shell script "date -jf '%%Y-%%m-%%dT%%H:%%M:%%S' '%s' '+%%s'") as integer - (do shell script "date '+%%s'") as integer)
tell application "Reminders"
	repeat with a in accounts
		try
			set theList to list "%s" of a
			set matchedTasks to (reminders in theList whose name is "%s" and completed is false)
			if (count of matchedTasks) > 0 then
				set due date of item 1 of matchedTasks to newDate
				return
			end if
		end try
	end repeat
end tell
`, iso, applescript.Escape(listName), applescript.Escape(t.Title))
	_, err := applescript.Run(script)
	return err
}

// deleteTask deletes a reminder, searching all accounts. Returns an error
// if no matching reminder was found anywhere — the previous version had no
// way to signal that: the per-account `try` only guarded against a single
// account erroring on the whose-search, and if nothing matched anywhere the
// script just finished normally, reporting success while deleting nothing.
// Same bug class fixed in calctl's DeleteEvent on 2026-08-01.
func deleteTask(t *models.Task) error {
	listName := t.List
	if listName == "" {
		listName = DefaultList()
	}
	script := fmt.Sprintf(`
set wasDeleted to false
tell application "Reminders"
	repeat with a in accounts
		try
			set theList to list "%s" of a
			set matchedTasks to (reminders in theList whose name is "%s" and completed is false)
			if (count of matchedTasks) is 0 then set matchedTasks to (reminders in theList whose name is "%s")
			if (count of matchedTasks) > 0 then
				delete item 1 of matchedTasks
				set wasDeleted to true
				exit repeat
			end if
		end try
	end repeat
end tell
return wasDeleted as string
`, applescript.Escape(listName), applescript.Escape(t.Title), applescript.Escape(t.Title))
	out, err := applescript.Run(script)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "true" {
		return fmt.Errorf("no reminder found matching %q in list %q", t.Title, listName)
	}
	return nil
}

func fetchViaAppleScript(listName string) ([]models.Task, error) {
	listFilter := ""
	if listName != "" {
		listFilter = fmt.Sprintf(`set theList to list "%s"
		set allReminders to reminders of theList`, applescript.Escape(listName))
	} else {
		listFilter = `set allReminders to {}
		repeat with a in accounts
			repeat with l in lists of a
				set allReminders to allReminders & (reminders of l)
			end repeat
		end repeat`
	}
	script := fmt.Sprintf(`
tell application "Reminders"
	%s
	set output to ""
	repeat with r in allReminders
		set rTitle to name of r
		set rList to name of containing list of r
		set rNotes to ""
		try
			if body of r is not missing value then set rNotes to body of r
		end try
		set rURL to ""
		try
			if url of r is not missing value then set rURL to url of r
		end try
		set rDone to "0"
		if completed of r then set rDone to "1"
		set rDue to ""
		try
			if due date of r is not missing value then
				set d to due date of r
				set rDue to ((year of d) as text) & "-"
			end if
		end try
		set output to output & "TITLE:" & rTitle & "\nLIST:" & rList & "\nNOTES:" & rNotes & "\nURL:" & rURL & "\nDONE:" & rDone & "\nUID:\nDUE:" & rDue & "\nPRIORITY:0\nCOMPLETED:\n---TASK---\n"
	end repeat
	return output
end tell
`, listFilter)
	out, err := applescript.Run(script)
	if err != nil {
		return nil, fmt.Errorf("applescript: %w", err)
	}
	return parseTasks(out), nil
}

func parseTasks(raw string) []models.Task {
	var tasks []models.Task
	for _, block := range strings.Split(clean(strings.ReplaceAll(raw, "\r", "\n")), "---TASK---") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		t := models.Task{
			Source:    "apple",
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
			Status:    "needsAction",
		}
		for _, line := range strings.Split(block, "\n") {
			line = strings.TrimSpace(line)
			key, val, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			val = strings.TrimSpace(val)
			switch key {
			case "TITLE":
				t.Title = val
			case "LIST":
				t.List = val
			case "NOTES":
				t.Notes = val
			case "URL":
				t.URL = val
			case "DONE":
				if val == "1" {
					t.Status = "completed"
				}
			case "UID":
				t.ExternalID = val
				if val != "" {
					t.ID = "apple-" + val
				}
			case "DUE":
				if val != "" {
					d, err := time.ParseInLocation("2006-01-02T15:04:05", val, time.Local)
					if err == nil {
						t.DueDate = &d
					}
				}
			case "PRIORITY":
				// ignore Apple-side priority; taskctl uses !! / ! title prefix instead
			case "COMPLETED":
				if val != "" {
					c, err := time.Parse(time.RFC3339, val)
					if err == nil {
						cl := c.Local()
						t.CompletedAt = &cl
					}
				}
			}
		}
		if t.Title == "" {
			continue
		}
		if t.ID == "" {
			t.ID = "apple-" + uuid.New().String()
		}
		tasks = append(tasks, t)
	}
	return tasks
}

func DefaultList() string {
	script := `tell application "Reminders" to return name of default list`
	out, err := applescript.Run(script)
	if err != nil || strings.TrimSpace(out) == "" {
		return "Reminders"
	}
	return strings.TrimSpace(out)
}

// NotifyDueTasks sends a macOS notification if tasks are due today or overdue.
func NotifyDueTasks(tasks []models.Task) {
	today := time.Now()
	eod := time.Date(today.Year(), today.Month(), today.Day(), 23, 59, 59, 0, time.Local)
	var titles []string
	for _, t := range tasks {
		if !t.Done() && t.DueDate != nil && !t.DueDate.After(eod) {
			titles = append(titles, t.Title)
		}
	}
	if len(titles) == 0 {
		return
	}
	msg := fmt.Sprintf("%d task(s) due: %s", len(titles), strings.Join(titles[:min(3, len(titles))], ", "))
	if len(titles) > 3 {
		msg += "…"
	}
	script := fmt.Sprintf(`display notification "%s" with title "taskctl — Due Today" sound name "Ping"`,
		applescript.Escape(msg))
	_ = exec.Command("osascript", "-e", script).Run()
}

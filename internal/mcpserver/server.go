package mcpserver

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/aeon022/missionctl-core/dateutil"
	"github.com/aeon022/taskctl/internal/config"
	"github.com/aeon022/taskctl/internal/models"
	"github.com/aeon022/taskctl/internal/reminders"
	"github.com/aeon022/taskctl/internal/store"
	"github.com/aeon022/taskctl/internal/tasks"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func Serve() error {
	s := server.NewMCPServer("taskctl", "0.1.0",
		server.WithToolCapabilities(true),
	)
	s.AddTool(toolToday(), handleToday)
	s.AddTool(toolWeekTasks(), handleWeekTasks)
	s.AddTool(toolListTasks(), handleListTasks)
	s.AddTool(toolSync(), handleSync)
	s.AddTool(toolCreateTask(), handleCreateTask)
	s.AddTool(toolCompleteTask(), handleCompleteTask)
	s.AddTool(toolDeleteTask(), confirmed(handleDeleteTask))
	s.AddTool(toolDeleteTasks(), confirmed(handleDeleteTasks))
	s.AddTool(toolFindDuplicates(), handleFindDuplicates)
	return server.ServeStdio(s)
}

// ── Tool definitions ──────────────────────────────────────────────────────────

func toolToday() mcp.Tool {
	return mcp.NewTool("today_tasks",
		mcp.WithDescription("Get tasks due today or overdue. Good for morning briefings."),
	)
}

func toolWeekTasks() mcp.Tool {
	return mcp.NewTool("week_tasks",
		mcp.WithDescription("Get tasks due this week (Monday to Sunday). Good for weekly planning and reviewing upcoming work."),
	)
}

func toolListTasks() mcp.Tool {
	return mcp.NewTool("list_tasks",
		mcp.WithDescription("List tasks from the local cache, optionally filtered by list or status."),
		mcp.WithString("list", mcp.Description("Filter by reminder list name")),
		mcp.WithString("status", mcp.Description("'needsAction' (default) or 'completed' or 'all'")),
		mcp.WithBoolean("overdue", mcp.Description("Only tasks due before today")),
		mcp.WithString("due_before", mcp.Description("Only tasks due on or before this date (YYYY-MM-DD)")),
	)
}

func toolSync() mcp.Tool {
	return mcp.NewTool("sync",
		mcp.WithDescription("Sync tasks from Apple Reminders into the local cache. Call this if task data seems stale."),
		mcp.WithString("list", mcp.Description("Sync only this list (optional)")),
	)
}

func toolCreateTask() mcp.Tool {
	return mcp.NewTool("create_task",
		mcp.WithDescription("Create a new task in Apple Reminders."),
		mcp.WithString("title", mcp.Required(), mcp.Description("Task title")),
		mcp.WithString("list", mcp.Description("Reminder list name")),
		mcp.WithString("due_date", mcp.Description("Due date in YYYY-MM-DD format")),
		mcp.WithString("notes", mcp.Description("Optional notes")),
		mcp.WithString("url", mcp.Description("Optional URL to attach to the task")),
	)
}

func toolCompleteTask() mcp.Tool {
	return mcp.NewTool("complete_task",
		mcp.WithDescription("Mark a task as completed in Apple Reminders."),
		mcp.WithString("title", mcp.Required(), mcp.Description("Exact task title")),
		mcp.WithString("list", mcp.Description("Reminder list name — helps find the task faster")),
	)
}

func toolDeleteTask() mcp.Tool {
	return mcp.NewTool("delete_task",
		confirmParam,
		mcp.WithDescription("Delete a task from Apple Reminders. Use list_tasks first to confirm the exact title."),
		mcp.WithString("title", mcp.Required(), mcp.Description("Exact task title")),
		mcp.WithString("list", mcp.Description("Reminder list name")),
	)
}

// ── Handlers ──────────────────────────────────────────────────────────────────

func handleToday(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	s, err := store.New(config.DBPath(), config.Shared())
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	defer s.Close()

	tasks, err := s.ListTasks(context.Background(), store.ListFilter{Status: "needsAction"})
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	today := time.Now()
	eod := dateutil.EndOfDay(today)
	var due []models.Task
	for _, t := range tasks {
		if t.DueDate != nil && !t.DueDate.After(eod) {
			due = append(due, t)
		}
	}
	return mcp.NewToolResultText(formatTasks(due, "Tasks due today/overdue")), nil
}

func handleWeekTasks(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	s, err := store.New(config.DBPath(), config.Shared())
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	defer s.Close()

	tasks, err := s.ListTasks(context.Background(), store.ListFilter{Status: "needsAction"})
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	mon, sun := dateutil.WeekRange(time.Now())
	var due []models.Task
	for _, t := range tasks {
		if t.DueDate != nil && !t.DueDate.Before(mon) && !t.DueDate.After(sun) {
			due = append(due, t)
		}
	}
	header := fmt.Sprintf("Tasks this week (%s – %s)",
		mon.Format("Mon Jan 02"), sun.Format("Mon Jan 02"))
	return mcp.NewToolResultText(formatTasks(due, header)), nil
}

func handleListTasks(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	listName := req.GetString("list", "")
	statusArg := req.GetString("status", "needsAction")
	if statusArg == "all" {
		statusArg = ""
	}

	s, err := store.New(config.DBPath(), config.Shared())
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	defer s.Close()

	tasks, err := s.ListTasks(context.Background(), store.ListFilter{List: listName, Status: statusArg})
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	var limit time.Time // exclusive
	if v := req.GetString("due_before", ""); v != "" {
		d, err := time.ParseInLocation("2006-01-02", v, time.Local)
		if err != nil {
			return mcp.NewToolResultError("invalid due_before, want YYYY-MM-DD"), nil
		}
		limit = d.AddDate(0, 0, 1)
	}
	if req.GetBool("overdue", false) {
		now := time.Now()
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
		if limit.IsZero() || today.Before(limit) {
			limit = today
		}
	}
	if !limit.IsZero() {
		tasks = dueBefore(tasks, limit)
	}
	return mcp.NewToolResultText(formatTasks(tasks, "Tasks")), nil
}

func dueBefore(tasks []models.Task, limit time.Time) []models.Task {
	var out []models.Task
	for _, t := range tasks {
		if t.DueDate != nil && t.DueDate.Before(limit) {
			out = append(out, t)
		}
	}
	return out
}

func handleSync(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	listName := req.GetString("list", "")
	tasks, err := reminders.FetchTasks(listName)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	s, err := store.New(config.DBPath(), config.Shared())
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	defer s.Close()
	ctx := context.Background()
	_ = s.DeleteBySource(ctx, "apple")
	s.OverrideWithPendingStatus(ctx, tasks)
	for i := range tasks {
		if s.IsPendingDelete(ctx, tasks[i].Title, tasks[i].List) {
			continue
		}
		_ = s.UpsertTask(ctx, &tasks[i])
	}

	_ = s.RemoveShadowedLocal(ctx)
	_ = s.PrunePendingDeletes(ctx)
	_ = s.PrunePendingStatus(ctx)
	return mcp.NewToolResultText(fmt.Sprintf("Synced %d tasks", len(tasks))), nil
}

func handleCreateTask(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	title := req.GetString("title", "")
	listName := req.GetString("list", "")
	dueStr := req.GetString("due_date", "")
	notes := req.GetString("notes", "")
	url := req.GetString("url", "")

	if title == "" {
		return mcp.NewToolResultError("title is required"), nil
	}

	var due *time.Time
	if dueStr != "" {
		d, err := time.ParseInLocation("2006-01-02", dueStr, time.Local)
		if err != nil {
			return mcp.NewToolResultError("invalid due_date: " + err.Error()), nil
		}
		due = &d
	}

	s, err := store.New(config.DBPath(), config.Shared())
	if err == nil {
		defer s.Close()
	}

	t, err := tasks.Create(s, title, listName, notes, url, due)
	if err != nil {
		return mcp.NewToolResultError("create failed: " + err.Error()), nil
	}

	dueOut := ""
	if t.DueDate != nil {
		dueOut = " due " + t.DueDate.Format("Mon, Jan 02 2006")
	}
	return mcp.NewToolResultText(fmt.Sprintf("Created: %s%s", title, dueOut)), nil
}

func handleCompleteTask(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	title := req.GetString("title", "")
	listName := req.GetString("list", "")

	if title == "" {
		return mcp.NewToolResultError("title is required"), nil
	}

	s, err := store.New(config.DBPath(), config.Shared())
	if err == nil {
		defer s.Close()
	}

	if err := tasks.Complete(s, title, listName); err != nil {
		return mcp.NewToolResultError("complete failed: " + err.Error()), nil
	}
	return mcp.NewToolResultText(fmt.Sprintf("Completed: %s", title)), nil
}

func handleDeleteTask(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	title := req.GetString("title", "")
	listName := req.GetString("list", "")

	if title == "" {
		return mcp.NewToolResultError("title is required"), nil
	}

	s, err := store.New(config.DBPath(), config.Shared())
	if err == nil {
		defer s.Close()
	}

	if err := tasks.Delete(s, title, listName); err != nil {
		return mcp.NewToolResultError("delete failed: " + err.Error()), nil
	}
	return mcp.NewToolResultText(fmt.Sprintf("Deleted: %s", title)), nil
}

func toolDeleteTasks() mcp.Tool {
	return mcp.NewTool("delete_tasks",
		confirmParam,
		mcp.WithDescription("Delete several tasks in one go. List them to the user and get approval first. Each entry removes one reminder, so a duplicate keeps its twin."),
		mcp.WithArray("tasks",
			mcp.Required(),
			mcp.Description("Tasks to delete"),
			mcp.Items(map[string]any{
				"type":       "object",
				"properties": map[string]any{"title": map[string]any{"type": "string"}, "list": map[string]any{"type": "string"}},
				"required":   []string{"title", "list"},
			}),
		),
	)
}

func handleDeleteTasks(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var args struct {
		Tasks []struct {
			Title string `json:"title"`
			List  string `json:"list"`
		} `json:"tasks"`
	}
	if err := req.BindArguments(&args); err != nil || len(args.Tasks) == 0 {
		return mcp.NewToolResultError("tasks must be a non-empty list of {title, list}"), nil
	}
	s, err := store.New(config.DBPath(), config.Shared())
	if err == nil {
		defer s.Close()
	}
	var report []string
	for _, a := range args.Tasks {
		if a.Title == "" || a.List == "" {
			report = append(report, fmt.Sprintf("Skipped %q: title and list are required", a.Title))
		} else if err := tasks.Delete(s, a.Title, a.List); err != nil {
			report = append(report, fmt.Sprintf("Failed: %s (%v)", a.Title, err))
		} else {
			report = append(report, fmt.Sprintf("Deleted: %s [%s]", a.Title, a.List))
		}
	}
	return mcp.NewToolResultText(strings.Join(report, "\n")), nil
}

func toolFindDuplicates() mcp.Tool {
	return mcp.NewTool("find_duplicates",
		mcp.WithDescription("Find open tasks that appear more than once (same title and due date, across lists; a short 'Prefix: ' is ignored). Read only."),
	)
}

func handleFindDuplicates(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	s, err := store.New(config.DBPath(), config.Shared())
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	defer s.Close()
	open, err := s.ListTasks(context.Background(), store.ListFilter{Status: "needsAction"})
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	groups := duplicates(open)
	if len(groups) == 0 {
		return mcp.NewToolResultText("No duplicates."), nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d duplicate groups:\n", len(groups))
	for _, g := range groups {
		b.WriteString("\n")
		for _, t := range g {
			due := ""
			if t.DueDate != nil {
				due = "  (due " + t.DueDate.Format("2006-01-02") + ")"
			}
			fmt.Fprintf(&b, "  [%s] %s%s\n", t.List, t.Title, due)
		}
	}
	return mcp.NewToolResultText(b.String()), nil
}

var titlePrefix = regexp.MustCompile(`^[^\s:]{2,20}:\s+`)

// duplicates groups tasks with the same title and due day. Recurring chores
// with different due dates are not duplicates.
func duplicates(open []models.Task) [][]models.Task {
	index := map[string]int{}
	var groups [][]models.Task
	for _, t := range open {
		key := strings.Join(strings.Fields(strings.ToLower(titlePrefix.ReplaceAllString(t.Title, ""))), " ")
		if t.DueDate != nil {
			key += "|" + t.DueDate.Format("2006-01-02")
		}
		i, ok := index[key]
		if !ok {
			i = len(groups)
			index[key] = i
			groups = append(groups, nil)
		}
		groups[i] = append(groups[i], t)
	}
	var out [][]models.Task
	for _, g := range groups {
		// "Arbeit: Bericht" and "Privat: Bericht" are two different tasks
		prefixes := map[string]bool{}
		for _, t := range g {
			if p := strings.ToLower(titlePrefix.FindString(t.Title)); p != "" {
				prefixes[p] = true
			}
		}
		if len(g) > 1 && len(prefixes) < 2 {
			out = append(out, g)
		}
	}
	return out
}

// ── Helpers ───────────────────────────────────────────────────────────────────

func formatTasks(tasks []models.Task, heading string) string {
	if len(tasks) == 0 {
		return heading + ": no tasks found"
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("%s (%d):\n\n", heading, len(tasks)))
	curList := ""
	for _, t := range tasks {
		if t.List != curList {
			curList = t.List
			b.WriteString(fmt.Sprintf("[%s]\n", curList))
		}
		mark := "○"
		if t.Done() {
			mark = "✓"
		}
		due := ""
		if t.DueDate != nil {
			due = "  (due " + t.DueDate.Format("Mon Jan 02") + ")"
		}
		url := ""
		if t.URL != "" {
			url = "  " + t.URL
		}
		b.WriteString(fmt.Sprintf("  %s %s%s%s\n", mark, t.Title, due, url))
	}
	return b.String()
}

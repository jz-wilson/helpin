package service

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/helpin-ai/helpin/server/internal/authorization"
	"github.com/helpin-ai/helpin/server/internal/model"
	"github.com/helpin-ai/helpin/server/internal/repository"
)

func TestArchiveAndRestoreTask(t *testing.T) {
	for _, tt := range []struct {
		tool string
		want bool
	}{{tool: "archive_task", want: true}, {tool: "restore_task", want: false}} {
		t.Run(tt.tool, func(t *testing.T) {
			service, principal, actor, tasks, _ := setupMCPPMToolTest()
			if _, err := service.executeSpecialMCPTool(context.Background(), principal, actor, tt.tool,
				json.RawMessage(`{"task_id":"task-1"}`)); err != nil {
				t.Fatalf("%s error = %v", tt.tool, err)
			}
			if tasks.updateID != "task-1" || tasks.updateRequest.Archived == nil || *tasks.updateRequest.Archived != tt.want {
				t.Fatalf("update = %s %#v", tasks.updateID, tasks.updateRequest)
			}
		})
	}
}

func TestArchiveTaskHidesOtherWorkspaces(t *testing.T) {
	service, principal, actor, tasks, _ := setupMCPPMToolTest()
	tasks.tasks["task-1"].Task.WorkspaceID = "workspace-other"
	_, err := service.executeSpecialMCPTool(context.Background(), principal, actor, "archive_task",
		json.RawMessage(`{"task_id":"task-1"}`))
	if !errors.Is(err, ErrMCPNotFound) || tasks.updateID != "" {
		t.Fatalf("error = %v, update = %q", err, tasks.updateID)
	}
}

func TestListTaskCommentsExposesOnlyPublicFields(t *testing.T) {
	service, principal, actor, _, _ := setupMCPPMToolTest()
	service.pmComments = fakeMCPPMCommentLister{
		{
			Comment: model.PMComment{ID: "c-1", AuthorID: "user-2", Body: "Looks good"},
			Author:  model.User{ID: "user-2", FullName: "Sam Lee", Email: "sam@example.com"},
			Replies: []model.CommentWithAuthor{{
				Comment: model.PMComment{ID: "c-2", AuthorID: "user-1", Body: "Thanks"},
				Author:  model.User{ID: "user-1", FullName: "Ava"},
			}},
		},
	}
	result, err := service.executeSpecialMCPTool(context.Background(), principal, actor, "list_task_comments",
		json.RawMessage(`{"task_id":"task-1"}`))
	if err != nil {
		t.Fatalf("list_task_comments error = %v", err)
	}
	encoded, err := json.Marshal(result.Data)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !jsonContains(encoded, `"author_name":"Sam Lee"`) || !jsonContains(encoded, `"body":"Thanks"`) {
		t.Fatalf("comments = %s", encoded)
	}
	if jsonContains(encoded, "sam@example.com") {
		t.Fatalf("comments leaked author email: %s", encoded)
	}
}

func numberedMCPComments(n, bodyBytes int) fakeMCPPMCommentLister {
	threads := make(fakeMCPPMCommentLister, 0, n)
	for i := 1; i <= n; i++ {
		threads = append(threads, model.CommentWithAuthor{
			Comment: model.PMComment{ID: "c-" + strconv.Itoa(i), AuthorID: "user-1", Body: strings.Repeat("x", bodyBytes)},
			Author:  model.User{ID: "user-1", FullName: "Ava"},
		})
	}
	return threads
}

func listCommentsData(t *testing.T, arguments string, threads fakeMCPPMCommentLister) map[string]any {
	t.Helper()
	service, principal, actor, _, _ := setupMCPPMToolTest()
	service.pmComments = threads
	result, err := service.executeSpecialMCPTool(context.Background(), principal, actor, "list_task_comments", json.RawMessage(arguments))
	if err != nil {
		t.Fatalf("list_task_comments error = %v", err)
	}
	data, ok := result.Data.(map[string]any)
	if !ok {
		t.Fatalf("data = %#v", result.Data)
	}
	return data
}

func commentIDs(t *testing.T, data map[string]any) []string {
	t.Helper()
	items, _ := data["items"].([]map[string]any)
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item["id"].(string))
	}
	return ids
}

func TestListTaskCommentsPagesWithLimitAndOffset(t *testing.T) {
	threads := numberedMCPComments(5, 10)
	data := listCommentsData(t, `{"task_id":"task-1","limit":2,"offset":2}`, threads)
	if got := strings.Join(commentIDs(t, data), ","); got != "c-3,c-4" {
		t.Fatalf("page ids = %s, want c-3,c-4", got)
	}
	if data["total"] != 5 || data["has_more"] != true || data["next_offset"] != 4 {
		t.Fatalf("paging = total %v has_more %v next_offset %v", data["total"], data["has_more"], data["next_offset"])
	}
	last := listCommentsData(t, `{"task_id":"task-1","limit":2,"offset":4}`, threads)
	if got := strings.Join(commentIDs(t, last), ","); got != "c-5" || last["has_more"] != false {
		t.Fatalf("last page ids = %s has_more = %v", got, last["has_more"])
	}
	if _, present := last["next_offset"]; present {
		t.Fatalf("last page must not carry next_offset: %v", last["next_offset"])
	}
}

func TestListTaskCommentsStaysUnderResultCap(t *testing.T) {
	// 6 threads of 100 KB would be ~600 KB. The page must be cut to fit and
	// say how to continue, so a card with a huge history stays readable.
	threads := numberedMCPComments(6, 100*1024)
	data := listCommentsData(t, `{"task_id":"task-1"}`, threads)
	encoded, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if len(encoded) >= _mcpResultMaxBytes {
		t.Fatalf("page is %d bytes, want under cap %d", len(encoded), _mcpResultMaxBytes)
	}
	ids := commentIDs(t, data)
	if len(ids) == 0 || len(ids) >= 6 || data["has_more"] != true || data["next_offset"] != len(ids) {
		t.Fatalf("ids = %v has_more = %v next_offset = %v", ids, data["has_more"], data["next_offset"])
	}
}

// clientReplyLimit is where Claude Code stops accepting a tool reply: 39,850
// characters were accepted and 40,508 refused (measured 2026-12-26). A refused
// reply reaches the model as an error, so a page has to fit under it.
const clientReplyLimit = 40_000

// htmlMCPComments builds comments whose bodies grow when encoded, because JSON
// escapes every angle bracket to six characters.
func htmlMCPComments(n int) fakeMCPPMCommentLister {
	threads := numberedMCPComments(n, 0)
	for i := range threads {
		threads[i].Comment.Body = strings.Repeat("<li><p>done</p></li>", 100)
	}
	return threads
}

func TestListTaskCommentsPagesFitTheClientReplyLimit(t *testing.T) {
	const count = 40
	seen := 0
	for offset, pages := 0, 0; ; pages++ {
		if pages > count {
			t.Fatal("paging did not finish")
		}
		data := listCommentsData(t, `{"task_id":"task-1","offset":`+strconv.Itoa(offset)+`}`, htmlMCPComments(count))
		encoded, err := json.Marshal(data)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if len(encoded) >= clientReplyLimit {
			t.Fatalf("page at offset %d is %d bytes, want under %d", offset, len(encoded), clientReplyLimit)
		}
		seen += len(commentIDs(t, data))
		if data["has_more"] != true {
			break
		}
		offset = data["next_offset"].(int)
	}
	if seen != count {
		t.Fatalf("read %d threads over all pages, want %d", seen, count)
	}
}

func TestTaskContextReplyFitsTheClientReplyLimit(t *testing.T) {
	for _, tc := range []struct {
		name             string
		tasks            int
		descriptionBytes int
	}{
		{"one task", 1, 0},
		{"one task with a long description", 1, 20_000},
		{"five tasks share the room", 5, 1_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := make([]model.TaskContextItem, tc.tasks)
			threads := make([][]model.CommentWithAuthor, tc.tasks)
			for i := range items {
				items[i] = model.TaskContextItem{TaskID: "task-" + strconv.Itoa(i), DescriptionText: strings.Repeat("d", tc.descriptionBytes)}
				threads[i] = htmlMCPComments(40)
			}
			attachTaskContextComments(items, threads, 0, 0)
			encoded, err := json.Marshal(model.GetTaskContextResult{Tasks: items})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if len(encoded) >= clientReplyLimit {
				t.Fatalf("reply is %d bytes, want under %d", len(encoded), clientReplyLimit)
			}
			for _, item := range items {
				if len(item.Comments) == 0 || item.CommentsTotal != 40 || !item.CommentsHasMore || item.CommentsNextOffset != len(item.Comments) {
					t.Fatalf("%s = %d comments, total %d, has_more %v, next %d", item.TaskID, len(item.Comments), item.CommentsTotal, item.CommentsHasMore, item.CommentsNextOffset)
				}
			}
		})
	}
}

func TestTaskContextCommentsKeepOneCommentWhenTheRestFillsTheReply(t *testing.T) {
	items := []model.TaskContextItem{{TaskID: "task-1", DescriptionText: strings.Repeat("d", 2*_mcpCommentsPageBudget)}}
	attachTaskContextComments(items, [][]model.CommentWithAuthor{numberedMCPComments(3, 10)}, 0, 0)
	if len(items[0].Comments) != 1 || !items[0].CommentsHasMore || items[0].CommentsNextOffset != 1 {
		t.Fatalf("page = %d comments, has_more %v, next %d", len(items[0].Comments), items[0].CommentsHasMore, items[0].CommentsNextOffset)
	}
}

func TestTaskCommentsWithEqualTimestampsKeepOneOrder(t *testing.T) {
	// Imported comments can share a timestamp. Offset paging needs one order, or
	// a thread is repeated on one page and missing from the next.
	db := newTestDB(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, id := range []string{"c-3", "c-1", "c-2"} {
		mustExec(t, db, `INSERT INTO pm_comments (id, workspace_id, entity_type, entity_id, author_id, body, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			id, "ws-1", "task", "task-1", "user-1", "same moment", at)
	}
	threads, err := repository.NewPMCommentRepository(db).List(context.Background(), "task", "task-1")
	if err != nil {
		t.Fatalf("list comments: %v", err)
	}
	ids := make([]string, 0, len(threads))
	for _, thread := range threads {
		ids = append(ids, thread.Comment.ID)
	}
	if got := strings.Join(ids, ","); got != "c-1,c-2,c-3" {
		t.Fatalf("order = %s, want c-1,c-2,c-3", got)
	}
}

func TestListTaskCommentsAlwaysReturnsFirstThread(t *testing.T) {
	data := listCommentsData(t, `{"task_id":"task-1"}`, numberedMCPComments(2, 230*1024))
	if got := strings.Join(commentIDs(t, data), ","); got != "c-1" || data["has_more"] != true {
		t.Fatalf("ids = %s has_more = %v, want c-1 and has_more", got, data["has_more"])
	}
}

func TestListTaskCommentsRejectsBadPaging(t *testing.T) {
	service, principal, actor, _, _ := setupMCPPMToolTest()
	service.pmComments = numberedMCPComments(1, 1)
	for _, arguments := range []string{
		`{"task_id":"task-1","limit":0}`,
		`{"task_id":"task-1","limit":-1}`,
		`{"task_id":"task-1","offset":-1}`,
	} {
		_, err := service.executeSpecialMCPTool(context.Background(), principal, actor, "list_task_comments", json.RawMessage(arguments))
		if !errors.Is(err, ErrMCPInvalidArguments) {
			t.Fatalf("%s error = %v, want ErrMCPInvalidArguments", arguments, err)
		}
	}
}

func TestListTaskCommentsSchemaPublishesPaging(t *testing.T) {
	for _, tool := range pmParityMCPToolDefinitions() {
		if tool.Name != "list_task_comments" {
			continue
		}
		properties, _ := tool.InputSchema["properties"].(map[string]any)
		for _, key := range []string{"task_id", "limit", "offset"} {
			if _, ok := properties[key]; !ok {
				t.Fatalf("list_task_comments schema missing %q", key)
			}
		}
		return
	}
	t.Fatal("list_task_comments definition missing")
}

func TestOversizeMCPResultIsAClearToolError(t *testing.T) {
	err := checkMCPResultSize(make([]byte, _mcpResultMaxBytes+1))
	var toolErr *MCPToolError
	if !errors.As(err, &toolErr) || toolErr.Code != MCPErrorCodeResultTooLarge {
		t.Fatalf("error = %v, want MCPToolError %s", err, MCPErrorCodeResultTooLarge)
	}
	if !strings.Contains(strings.ToLower(toolErr.Message), "narrow the request") {
		t.Fatalf("message = %q, want narrowing guidance", toolErr.Message)
	}
	if got := mcpReasonCode(err); got != "result_too_large" {
		t.Fatalf("reason code = %q, want result_too_large", got)
	}
	if err := checkMCPResultSize(make([]byte, _mcpResultMaxBytes)); err != nil {
		t.Fatalf("result exactly at cap error = %v, want nil", err)
	}
}

func TestTaskContextCommentsPageIsBoundedAndReportsMore(t *testing.T) {
	threads := []model.CommentWithAuthor(numberedMCPComments(120, 10))
	page := pageTaskContextComments(threads, 0, 0, _mcpCommentsPageBudget)
	if len(page.Comments) != _mcpCommentsDefaultLimit || page.Total != 120 || !page.HasMore || page.NextOffset != _mcpCommentsDefaultLimit {
		t.Fatalf("default page = %d comments, total %d, has_more %v, next %d", len(page.Comments), page.Total, page.HasMore, page.NextOffset)
	}
	if page.Comments[0].CommentID != "c-1" {
		t.Fatalf("first comment = %s, want c-1", page.Comments[0].CommentID)
	}
	next := pageTaskContextComments(threads, 50, page.NextOffset, _mcpCommentsPageBudget)
	if next.Comments[0].CommentID != "c-51" || len(next.Comments) != 50 {
		t.Fatalf("second page starts at %s with %d comments", next.Comments[0].CommentID, len(next.Comments))
	}
	tail := pageTaskContextComments(threads, 50, 100, _mcpCommentsPageBudget)
	if len(tail.Comments) != 20 || tail.HasMore {
		t.Fatalf("tail = %d comments, has_more %v", len(tail.Comments), tail.HasMore)
	}
	past := pageTaskContextComments(threads, 50, 500, _mcpCommentsPageBudget)
	if len(past.Comments) != 0 || past.HasMore || past.Total != 120 {
		t.Fatalf("offset past end = %#v", past)
	}
	big := pageTaskContextComments([]model.CommentWithAuthor(numberedMCPComments(6, 100*1024)), 0, 0, _mcpCommentsPageBudget)
	if len(big.Comments) == 0 || len(big.Comments) >= 6 || !big.HasMore || big.NextOffset != len(big.Comments) {
		t.Fatalf("oversize page = %d comments, has_more %v, next %d", len(big.Comments), big.HasMore, big.NextOffset)
	}
}

type fakeMCPPMCommentLister []model.CommentWithAuthor

func (f fakeMCPPMCommentLister) List(context.Context, string, string) ([]model.CommentWithAuthor, error) {
	return f, nil
}

func jsonContains(encoded []byte, fragment string) bool {
	return strings.Contains(string(encoded), fragment)
}

func TestResolveMCPTaskKeyArgument(t *testing.T) {
	commands := NewInternalCommandService(nil, nil, nil, nil, nil, nil, nil, nil)
	service := &MCPService{commands: commands}
	principal := &model.MCPPrincipal{WorkspaceID: "workspace-1", UserID: "user-1"}
	actor := &authorization.Actor{WorkspaceID: "workspace-1", UserID: "user-1", Role: "admin"}
	for _, arguments := range []string{
		`{"task_id":"4c7bf8bc-5be1-7abd-8eed-b26ab273d21e"}`,
		`{"document_id":"HEL-120"}`,
		`{"task_id":"not-a-key"}`,
	} {
		got, err := service.resolveMCPTaskKeyArgument(context.Background(), principal, actor, json.RawMessage(arguments))
		if err != nil || string(got) != arguments {
			t.Fatalf("resolve(%s) = %s, %v; want unchanged", arguments, got, err)
		}
	}
	_, err := service.resolveMCPTaskKeyArgument(context.Background(), principal, actor, json.RawMessage(`{"task_id":"hel-120"}`))
	if !errors.Is(err, ErrMCPNotFound) {
		t.Fatalf("unresolvable key error = %v, want ErrMCPNotFound", err)
	}
}

type fakeMCPPMCommentDeleter struct {
	comments  map[string]*model.PMComment
	deletedID string
	isAdmin   bool
	actorID   string
	workspace string
}

func (f *fakeMCPPMCommentDeleter) Get(_ context.Context, id string) (*model.PMComment, error) {
	return f.comments[id], nil
}

func (f *fakeMCPPMCommentDeleter) Delete(_ context.Context, id, actorID string, isAdmin bool, workspaceID string) error {
	f.deletedID, f.actorID, f.isAdmin, f.workspace = id, actorID, isAdmin, workspaceID
	return nil
}

func setupDeleteTaskCommentTest() (*MCPService, *model.MCPPrincipal, *authorization.Actor, *fakeMCPPMCommentDeleter, *fakeMCPPMTaskService) {
	service, principal, actor, tasks, _ := setupMCPPMToolTest()
	tasks.tasks["task-other"] = &model.TaskDetail{Task: model.PMTask{ID: "task-other", WorkspaceID: "workspace-other"}}
	comments := &fakeMCPPMCommentDeleter{comments: map[string]*model.PMComment{
		"c-own":     {ID: "c-own", EntityType: "task", EntityID: "task-1", AuthorID: "user-1"},
		"c-theirs":  {ID: "c-theirs", EntityType: "task", EntityID: "task-1", AuthorID: "user-2"},
		"c-foreign": {ID: "c-foreign", EntityType: "task", EntityID: "task-other", AuthorID: "user-1"},
		"c-epic":    {ID: "c-epic", EntityType: "epic", EntityID: "epic-1", AuthorID: "user-1"},
	}}
	service.pmCommentDeleter = comments
	return service, principal, actor, comments, tasks
}

func TestDeleteTaskCommentDeletesOwnComment(t *testing.T) {
	service, principal, actor, comments, _ := setupDeleteTaskCommentTest()
	result, err := service.executeSpecialMCPTool(context.Background(), principal, actor, "delete_task_comment",
		json.RawMessage(`{"comment_id":"c-own"}`))
	if err != nil {
		t.Fatalf("delete_task_comment error = %v", err)
	}
	if comments.deletedID != "c-own" || comments.isAdmin || comments.actorID != "user-1" || comments.workspace != "workspace-1" {
		t.Fatalf("delete call = %+v", comments)
	}
	encoded, _ := json.Marshal(result.Data)
	if !jsonContains(encoded, `"comment_id":"c-own"`) || !jsonContains(encoded, `"task_id":"task-1"`) {
		t.Fatalf("result = %s", encoded)
	}
}

func TestDeleteTaskCommentRejectsOtherAuthors(t *testing.T) {
	service, principal, actor, comments, _ := setupDeleteTaskCommentTest()
	_, err := service.executeSpecialMCPTool(context.Background(), principal, actor, "delete_task_comment",
		json.RawMessage(`{"comment_id":"c-theirs"}`))
	if !errors.Is(err, ErrMCPForbidden) || comments.deletedID != "" {
		t.Fatalf("error = %v, deleted = %q", err, comments.deletedID)
	}
}

func TestDeleteTaskCommentHidesMissingAndForeignComments(t *testing.T) {
	for _, id := range []string{"missing", "c-foreign", "c-epic"} {
		t.Run(id, func(t *testing.T) {
			service, principal, actor, comments, _ := setupDeleteTaskCommentTest()
			_, err := service.executeSpecialMCPTool(context.Background(), principal, actor, "delete_task_comment",
				json.RawMessage(`{"comment_id":"`+id+`"}`))
			if !errors.Is(err, ErrMCPNotFound) || comments.deletedID != "" {
				t.Fatalf("error = %v, deleted = %q", err, comments.deletedID)
			}
		})
	}
}

func TestDeleteTaskCommentToolDefinition(t *testing.T) {
	var tool MCPToolDefinition
	for _, candidate := range pmParityMCPToolDefinitions() {
		if candidate.Name == "delete_task_comment" {
			tool = candidate
		}
	}
	if tool.Scope != MCPScopePMWrite || tool.Permission != authorization.PermPMEdit || !tool.Mutating || !tool.Destructive {
		t.Fatalf("definition = %+v", tool)
	}
	if _, ok := tool.InputSchema["properties"].(map[string]any)["idempotency_key"]; !ok {
		t.Fatalf("schema lacks idempotency_key: %v", tool.InputSchema)
	}
}

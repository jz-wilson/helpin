package service

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/helpin-ai/helpin/server/internal/model"
)

const (
	// _mcpCommentsDefaultLimit is the page size when a caller sends no limit.
	_mcpCommentsDefaultLimit = 50
	// _mcpCommentsMaxLimit is the largest page a caller may ask for.
	_mcpCommentsMaxLimit = 200
	// _mcpCommentsPageBudget keeps a reply with comments readable by the MCP
	// client, not only under _mcpResultMaxBytes: Claude Code refuses a tool reply
	// over about 40,000 characters.
	_mcpCommentsPageBudget = 32 * 1024
)

// MCPErrorCodeResultTooLarge reports a tool reply over the result cap.
const MCPErrorCodeResultTooLarge = "RESULT_TOO_LARGE"

// checkMCPResultSize returns a client-actionable error when an encoded tool
// result is over the cap, instead of the generic failure message.
func checkMCPResultSize(encoded []byte) error {
	if len(encoded) <= _mcpResultMaxBytes {
		return nil
	}
	return newMCPToolError(MCPErrorCodeResultTooLarge, fmt.Sprintf(
		"The result is too large (%d bytes, cap %d). Narrow the request: ask for fewer items, or read it in pages with this tool's limit and offset arguments. If a page of one item is still too large, skip that item by raising the offset by one.",
		len(encoded), _mcpResultMaxBytes))
}

// commentPageWindow returns the [start, end) window of items for one page. It
// stops at limit items or when adding another item would pass budget bytes,
// but always includes at least one item when any remain, so paging advances.
func commentPageWindow(count, limit, offset, budget int, size func(int) int) (start, end int) {
	if limit <= 0 {
		limit = _mcpCommentsDefaultLimit
	}
	if limit > _mcpCommentsMaxLimit {
		limit = _mcpCommentsMaxLimit
	}
	if offset < 0 {
		offset = 0
	}
	if offset >= count {
		return count, count
	}
	end = offset
	used := 0
	for end < count && end-offset < limit {
		itemSize := size(end)
		if end > offset && used+itemSize > budget {
			break
		}
		used += itemSize
		end++
	}
	return offset, end
}

// mcpCommentPaging describes a page for the caller.
type mcpCommentPaging struct {
	Total      int
	HasMore    bool
	NextOffset int
}

func newMCPCommentPaging(total, end int) mcpCommentPaging {
	paging := mcpCommentPaging{Total: total, HasMore: end < total}
	if paging.HasMore {
		paging.NextOffset = end
	}
	return paging
}

// pagedMCPCommentViews returns one page of comment threads as public views.
func pagedMCPCommentViews(threads []model.CommentWithAuthor, limit, offset int) ([]map[string]any, mcpCommentPaging) {
	views := make([]map[string]any, len(threads))
	size := func(i int) int {
		views[i] = mcpCommentView(threads[i])
		return encodedSize(views[i])
	}
	start, end := commentPageWindow(len(threads), limit, offset, _mcpCommentsPageBudget, size)
	return views[start:end], newMCPCommentPaging(len(threads), end)
}

// encodedSize returns the JSON size of a value, which can be several times its
// raw length because angle brackets are escaped. A value that cannot be encoded
// counts as a full page.
func encodedSize(value any) int {
	encoded, err := json.Marshal(value)
	if err != nil {
		return _mcpCommentsPageBudget
	}
	return len(encoded)
}

// taskContextCommentPage is one page of comments inside get_task_context.
type taskContextCommentPage struct {
	Comments   []model.TaskContextComment
	Total      int
	HasMore    bool
	NextOffset int
}

// attachTaskContextComments adds one page of threads[i] to items[i]. The items
// must be complete apart from their comments: what they already take up is
// subtracted from the reply's budget, and the tasks share the rest evenly. Every
// task with comments left still gets at least one.
func attachTaskContextComments(items []model.TaskContextItem, threads [][]model.CommentWithAuthor, limit, offset int) {
	if len(items) == 0 {
		return
	}
	budget := (_mcpCommentsPageBudget - encodedSize(items)) / len(items)
	for i := range items {
		page := pageTaskContextComments(threads[i], limit, offset, budget)
		items[i].Comments = page.Comments
		items[i].CommentsTotal, items[i].CommentsHasMore, items[i].CommentsNextOffset = page.Total, page.HasMore, page.NextOffset
	}
}

// pageTaskContextComments returns one page of a task's comments within budget
// bytes, oldest first, with the total and where the next page starts.
func pageTaskContextComments(threads []model.CommentWithAuthor, limit, offset, budget int) taskContextCommentPage {
	views := make([]model.TaskContextComment, len(threads))
	size := func(i int) int {
		thread := threads[i]
		views[i] = model.TaskContextComment{
			CommentID:  thread.Comment.ID,
			AuthorID:   thread.Author.ID,
			AuthorName: thread.Author.FullName,
			Body:       strings.TrimSpace(thread.Comment.Body),
			ReplyCount: thread.ReplyCount,
		}
		return encodedSize(views[i])
	}
	start, end := commentPageWindow(len(threads), limit, offset, budget, size)
	paging := newMCPCommentPaging(len(threads), end)
	return taskContextCommentPage{
		Comments:   views[start:end],
		Total:      paging.Total,
		HasMore:    paging.HasMore,
		NextOffset: paging.NextOffset,
	}
}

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
	// _mcpCommentsPageBudget keeps one list_task_comments page well under
	// _mcpResultMaxBytes, so a card with a long history stays readable.
	_mcpCommentsPageBudget = 192 * 1024
	// _mcpTaskContextCommentsBudget is the per-task comment budget in
	// get_task_context, which can return up to 50 tasks in one reply.
	_mcpTaskContextCommentsBudget = 48 * 1024
	// _mcpCommentOverheadBytes approximates the JSON keys and IDs around a
	// comment body in a task-context comment.
	_mcpCommentOverheadBytes = 256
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
		"The result is too large (%d bytes, cap %d). Narrow the request: use limit and offset to read it in pages, or ask for fewer items.",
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
	sizes := make([]int, len(threads))
	size := func(i int) int {
		if views[i] == nil {
			views[i] = mcpCommentView(threads[i])
			encoded, err := json.Marshal(views[i])
			if err != nil {
				sizes[i] = _mcpCommentsPageBudget
			} else {
				sizes[i] = len(encoded)
			}
		}
		return sizes[i]
	}
	start, end := commentPageWindow(len(threads), limit, offset, _mcpCommentsPageBudget, size)
	return views[start:end], newMCPCommentPaging(len(threads), end)
}

// taskContextCommentPage is one page of comments inside get_task_context.
type taskContextCommentPage struct {
	Comments   []model.TaskContextComment
	Total      int
	HasMore    bool
	NextOffset int
}

// pageTaskContextComments returns one bounded page of a task's comments, oldest
// first, with the total and where the next page starts.
func pageTaskContextComments(threads []model.CommentWithAuthor, limit, offset int) taskContextCommentPage {
	bodies := make([]string, len(threads))
	for i, thread := range threads {
		bodies[i] = thread.Comment.Body
	}
	start, end := commentPageWindow(len(threads), limit, offset, _mcpTaskContextCommentsBudget,
		func(i int) int { return len(bodies[i]) + _mcpCommentOverheadBytes })
	page := taskContextCommentPage{Comments: make([]model.TaskContextComment, 0, end-start)}
	for _, thread := range threads[start:end] {
		page.Comments = append(page.Comments, model.TaskContextComment{
			CommentID:  thread.Comment.ID,
			AuthorID:   thread.Author.ID,
			AuthorName: thread.Author.FullName,
			Body:       strings.TrimSpace(thread.Comment.Body),
			ReplyCount: thread.ReplyCount,
		})
	}
	paging := newMCPCommentPaging(len(threads), end)
	page.Total, page.HasMore, page.NextOffset = paging.Total, paging.HasMore, paging.NextOffset
	return page
}

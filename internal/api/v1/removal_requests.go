package v1

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/beacon-stack/prism/internal/core/removal"
)

type removalRequestBody struct {
	ID          string     `json:"id"`
	Path        string     `json:"path" doc:"The file to remove"`
	SizeBytes   int64      `json:"size_bytes" doc:"Its size when it was marked"`
	Reason      string     `json:"reason" enum:"duplicate_title,duplicate_identical,other"`
	Note        string     `json:"note,omitempty" doc:"What the requester said about it"`
	KeepPath    string     `json:"keep_path,omitempty" doc:"The copy that is kept, when this one is a duplicate"`
	RequestedBy string     `json:"requested_by,omitempty" doc:"The app that marked it, such as atlas"`
	Status      string     `json:"status" enum:"pending,removed,dismissed"`
	LastError   string     `json:"last_error,omitempty" doc:"Why the last attempt to remove it left it alone"`
	CreatedAt   time.Time  `json:"created_at"`
	ResolvedAt  *time.Time `json:"resolved_at,omitempty"`
	MovieFileID string     `json:"movie_file_id,omitempty" doc:"Set when Prism tracks the file"`
	MovieID     string     `json:"movie_id,omitempty"`
	MovieTitle  string     `json:"movie_title,omitempty"`
	OnlyFile    bool       `json:"only_file" doc:"It is the movie's one file: removing it leaves the movie without any"`
}

func toRemovalRequestBody(r removal.Request) *removalRequestBody {
	return &removalRequestBody{
		ID: r.ID, Path: r.Path, SizeBytes: r.SizeBytes, Reason: r.Reason, Note: r.Note, KeepPath: r.KeepPath,
		RequestedBy: r.RequestedBy, Status: r.Status, LastError: r.LastError, CreatedAt: r.CreatedAt,
		ResolvedAt: r.ResolvedAt, MovieFileID: r.MovieFileID, MovieID: r.MovieID, MovieTitle: r.MovieTitle,
		OnlyFile: r.OnlyFile,
	}
}

type removalRequestCreateInput struct {
	Body struct {
		Path         string `json:"path" doc:"Absolute path of the file, inside one of Prism's library folders"`
		SizeBytes    int64  `json:"size_bytes" doc:"The file's size; a file of another size is refused"`
		ModifiedAtNs int64  `json:"modified_at_ns,omitempty" doc:"Its modification time in nanoseconds since 1970; checked when given"`
		Reason       string `json:"reason,omitempty" enum:"duplicate_title,duplicate_identical,other"`
		Note         string `json:"note,omitempty" maxLength:"500"`
		KeepPath     string `json:"keep_path,omitempty" doc:"The copy that is kept. Required for duplicate_identical, where the two are compared in full before one is removed"`
		RequestedBy  string `json:"requested_by,omitempty" maxLength:"64"`
	}
}

type removalRequestOutput struct {
	Body *removalRequestBody
}

type removalRequestListInput struct {
	Status string `query:"status" default:"pending" enum:"pending,removed,dismissed"`
}

type removalRequestListOutput struct {
	Body struct {
		Items   []*removalRequestBody `json:"items"`
		Pending int64                 `json:"pending" doc:"How many requests wait for a decision"`
	}
}

type removalRequestIDInput struct {
	ID string `path:"id"`
}

func removalError(err error, doing string) error {
	var refused *removal.RefusedError
	switch {
	case errors.As(err, &refused):
		return huma.Error422UnprocessableEntity(refused.Reason)
	case errors.Is(err, removal.ErrNotFound):
		return huma.Error404NotFound("removal request not found")
	case errors.Is(err, removal.ErrNotPending):
		return huma.Error409Conflict("this request was already decided")
	default:
		return huma.NewError(http.StatusInternalServerError, "failed to "+doing, err)
	}
}

// RegisterRemovalRequestRoutes registers the endpoints for files marked
// for removal. Marking a file removes nothing: POST .../remove does,
// after a person has looked at it.
func RegisterRemovalRequestRoutes(api huma.API, svc *removal.Service) {
	huma.Register(api, huma.Operation{
		OperationID:   "create-removal-request",
		Method:        http.MethodPost,
		Path:          "/api/v1/removal-requests",
		Summary:       "Mark a file for removal",
		Description:   "Puts the file on the list a person reviews. Nothing is removed. Refused with 422 when the file is not inside a library folder or is not the file described. Marking a file that already waits returns the waiting request.",
		Tags:          []string{"Removal requests"},
		DefaultStatus: http.StatusCreated,
	}, func(ctx context.Context, in *removalRequestCreateInput) (*removalRequestOutput, error) {
		r, err := svc.Create(ctx, removal.NewRequest{
			Path: in.Body.Path, SizeBytes: in.Body.SizeBytes, ModifiedAtNs: in.Body.ModifiedAtNs,
			Reason: in.Body.Reason, Note: in.Body.Note, KeepPath: in.Body.KeepPath, RequestedBy: in.Body.RequestedBy,
		})
		if err != nil {
			return nil, removalError(err, "mark the file")
		}
		return &removalRequestOutput{Body: toRemovalRequestBody(r)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-removal-requests",
		Method:      http.MethodGet,
		Path:        "/api/v1/removal-requests",
		Summary:     "List files marked for removal",
		Tags:        []string{"Removal requests"},
	}, func(ctx context.Context, in *removalRequestListInput) (*removalRequestListOutput, error) {
		rows, err := svc.List(ctx, in.Status, 0)
		if err != nil {
			return nil, removalError(err, "list removal requests")
		}
		pending, err := svc.CountPending(ctx)
		if err != nil {
			return nil, removalError(err, "count removal requests")
		}
		out := &removalRequestListOutput{}
		out.Body.Items = make([]*removalRequestBody, 0, len(rows))
		for _, r := range rows {
			out.Body.Items = append(out.Body.Items, toRemovalRequestBody(r))
		}
		out.Body.Pending = pending
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-removal-request",
		Method:      http.MethodGet,
		Path:        "/api/v1/removal-requests/{id}",
		Summary:     "Get one removal request",
		Tags:        []string{"Removal requests"},
	}, func(ctx context.Context, in *removalRequestIDInput) (*removalRequestOutput, error) {
		r, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, removalError(err, "read the removal request")
		}
		return &removalRequestOutput{Body: toRemovalRequestBody(r)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "approve-removal-request",
		Method:      http.MethodPost,
		Path:        "/api/v1/removal-requests/{id}/remove",
		Summary:     "Remove the file a request names",
		Description: "Deletes the file from disk, and Prism's record of it when it has one. The file is checked again first: it must still be inside a library folder and unchanged, and an identical copy is compared in full with the copy that is kept. 422 says why it was left alone.",
		Tags:        []string{"Removal requests"},
	}, func(ctx context.Context, in *removalRequestIDInput) (*removalRequestOutput, error) {
		if err := svc.Remove(ctx, in.ID); err != nil {
			return nil, removalError(err, "remove the file")
		}
		r, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, removalError(err, "read the removal request")
		}
		return &removalRequestOutput{Body: toRemovalRequestBody(r)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "dismiss-removal-request",
		Method:      http.MethodPost,
		Path:        "/api/v1/removal-requests/{id}/dismiss",
		Summary:     "Close a removal request and keep the file",
		Tags:        []string{"Removal requests"},
	}, func(ctx context.Context, in *removalRequestIDInput) (*removalRequestOutput, error) {
		if err := svc.Dismiss(ctx, in.ID); err != nil {
			return nil, removalError(err, "dismiss the request")
		}
		r, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, removalError(err, "read the removal request")
		}
		return &removalRequestOutput{Body: toRemovalRequestBody(r)}, nil
	})
}

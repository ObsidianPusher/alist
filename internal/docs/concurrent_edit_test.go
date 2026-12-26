package docs

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/alist-org/alist/v3/internal/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestDocumentWaitHonorsCancellation(t *testing.T) {
	for _, operation := range []string{"read", "update", "delete", "move", "refresh", "rebuild"} {
		t.Run(operation, func(t *testing.T) {
			svc := setupListService(t)
			before, err := svc.Read(context.Background(), "README.md", 0, 0)
			require.NoError(t, err)
			entered, resume := make(chan struct{}), make(chan struct{})
			var once sync.Once
			require.NoError(t, db.GetDb().Callback().Create().Before("gorm:create").Register("hold_document_write", func(tx *gorm.DB) {
				if tx.Statement.Schema != nil && tx.Statement.Schema.Name == "DocsHistory" {
					once.Do(func() { close(entered); <-resume })
				}
			}))
			holder := make(chan error, 1)
			go func() {
				_, err := svc.Update(context.Background(), "README.md", "holder", &before.Revision)
				holder <- err
			}()
			<-entered
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() {
				var err error
				switch operation {
				case "read":
					_, err = svc.Read(ctx, "README.md", 0, 0)
				case "update":
					_, err = svc.Update(ctx, "README.md", "canceled", &before.Revision)
				case "delete":
					err = svc.Delete(ctx, "README.md", before.Revision)
				case "move":
					err = svc.Move(ctx, "README.md", "moved.md", before.Revision)
				case "refresh":
					err = svc.RefreshIndex(ctx, "README.md")
				case "rebuild":
					err = svc.Rebuild(ctx)
				}
				result <- err
			}()
			cancel()
			select {
			case err := <-result:
				assert.ErrorIs(t, err, context.Canceled)
			case <-time.After(200 * time.Millisecond):
				t.Error("canceled request is still waiting for another document operation")
				close(resume)
				require.NoError(t, <-holder)
				<-result
				return
			}
			close(resume)
			require.NoError(t, <-holder)
		})
	}
}

func TestConcurrentEditsRejectSharedRevision(t *testing.T) {
	for _, kind := range []string{"update", "append"} {
		t.Run(kind, func(t *testing.T) {
			svc := setupListService(t)
			// Separate service handles must share the process-wide write protection.
			other := &Service{config: svc.config, index: svc.index}
			before, err := svc.Read(context.Background(), "README.md", 0, 0)
			require.NoError(t, err)
			type result struct {
				content string
				err     error
			}
			const writers = 16
			start := make(chan struct{})
			results := make(chan result, writers)
			for n := 0; n < writers; n++ {
				go func(n int) {
					<-start
					s := svc
					if n%2 == 1 {
						s = other
					}
					content := fmt.Sprintf("writer-%d", n)
					var err error
					if kind == "update" {
						_, err = s.Update(context.Background(), "README.md", content, &before.Revision)
					} else {
						_, err = s.Append(context.Background(), "README.md", "", content, before.Revision)
						content = "root\n" + content
					}
					results <- result{content, err}
				}(n)
			}
			close(start)
			successes, winner := 0, ""
			for n := 0; n < writers; n++ {
				r := <-results
				if r.err == nil {
					successes++
					winner = r.content
				} else {
					var conflict *ConflictError
					require.ErrorAs(t, r.err, &conflict)
				}
			}
			require.Equal(t, 1, successes, "only one edit may accept a revision")
			after, err := svc.Read(context.Background(), "README.md", 0, 0)
			require.NoError(t, err)
			require.Equal(t, winner, after.Content)
		})
	}
}

package connection

import (
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"go.uber.org/mock/gomock"
	gofrSQL "gofr.dev/pkg/gofr/datasource/sql"
)

// TestPushChecksAtMostEvery checks pushes look for empty properties once
// every pushCheckEvery per connection, however often they come, and only
// once the push is answered.
func TestPushChecksAtMostEvery(t *testing.T) {
	pushChecks.Lock()
	pushChecks.at = map[string]time.Time{}
	pushChecks.Unlock()
	var later []func()
	previous := background
	background = func(f func()) { later = append(later, f) }
	t.Cleanup(func() { background = previous })

	db, mock, metrics := gofrSQL.NewSQLMocks(t)
	metrics.EXPECT().RecordHistogram(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).AnyTimes()
	mock.ExpectExec(recordEmptySQL).WithArgs("pushed-id", sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 0))

	for range 2 {
		recordEmptyAfterPush(t.Context(), db, "pushed-id", Spec{}, nil)
	}
	if len(later) != 1 {
		t.Fatalf("pushes made %d checks, want 1", len(later))
	}
	later[0]()
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

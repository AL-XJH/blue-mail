package app

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestDeliveryAttemptFilterFitsPostgresInteger(t *testing.T) {
	codec := pgtype.NewMap()
	for _, column := range []string{"attempt_count", "attempts"} {
		for _, query := range []string{"minAttempts=0", "maxAttempts=0", "minAttempts=2147483647", "maxAttempts=2147483647", "minAttempts=2147483647&maxAttempts=2147483647"} {
			params, err := url.ParseQuery(query)
			if err != nil {
				t.Fatal(err)
			}
			_, args, err := deliveryAttemptFilter(params, column)
			if err != nil || len(args) == 0 {
				t.Fatalf("%s: args=%v err=%v", query, args, err)
			}
			for _, arg := range args {
				if _, err := codec.Encode(pgtype.Int4OID, pgtype.BinaryFormatCode, arg, nil); err != nil {
					t.Errorf("accepted filter cannot bind to PostgreSQL INTEGER: %v", err)
				}
			}
		}
		for _, query := range []string{
			"minAttempts=2147483648", "maxAttempts=2147483648",
			"minAttempts=9223372036854775807", "maxAttempts=9223372036854775807",
			"minAttempts=-1", "maxAttempts=-1", "minAttempts=2&maxAttempts=1",
		} {
			params, err := url.ParseQuery(query)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := deliveryAttemptFilter(params, column); err == nil {
				t.Errorf("accepted out-of-range filter: %s", query)
			}
		}
	}
	// Exercise pgx's actual encoding boundary without requiring a live server.
	if _, err := codec.Encode(pgtype.Int4OID, pgtype.BinaryFormatCode, int64(2147483648), nil); err == nil {
		t.Fatal("expected PostgreSQL int4 to reject the former accepted bound")
	}
}

func TestDeliveryAttemptFilterBoundsAcrossRoutes(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	reader := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "attempt-reader", []string{"domains:read"})}
	for _, route := range []struct {
		client *testClient
		path   string
	}{
		{admin, "/api/admin/delivery-queue"},
		{admin, "/api/admin/local-delivery-jobs"},
		{reader, "/api/open/v1/local-delivery-jobs"},
		{reader, "/api/open/local-delivery-jobs"},
	} {
		for _, query := range []string{"minAttempts=2147483648", "maxAttempts=2147483648", "minAttempts=9223372036854775807", "maxAttempts=9223372036854775807"} {
			if code := route.client.do("GET", route.path+"?"+query, nil, nil); code != http.StatusBadRequest {
				t.Errorf("%s?%s: status=%d, want 400", route.path, query, code)
			}
		}
		for _, query := range []string{"minAttempts=0&maxAttempts=0", "minAttempts=2147483647&maxAttempts=2147483647", "maxAttempts=2147483647"} {
			if code := route.client.do("GET", route.path+"?"+query, nil, nil); code != http.StatusOK {
				t.Errorf("%s?%s: status=%d, want 200", route.path, query, code)
			}
		}
	}
	if a.db.Stats().InUse != 0 {
		t.Error("attempt filter requests held a database connection")
	}
}

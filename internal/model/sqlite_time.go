package model

import (
	"context"
	"reflect"
	"time"

	"gorm.io/gorm/schema"
	"litepay/internal/sqlitetime"
)

// Go's time.Time fields keep their SQLite datetime type and native write format.
// On read, older ledgers may also contain a numeric offset followed by a zone name.
type paymentTime struct{}

func init() {
	schema.RegisterSerializer("payment_time", paymentTime{})
}

func (paymentTime) Scan(ctx context.Context, field *schema.Field, dst reflect.Value, src any) error {
	if src == nil {
		field.ReflectValueOf(ctx, dst).SetZero()
		return nil
	}
	var stamp sqlitetime.Time
	if err := stamp.Scan(src); err != nil {
		return err
	}
	return field.Set(ctx, dst, stamp.Time)
}

func (paymentTime) Value(_ context.Context, _ *schema.Field, _ reflect.Value, value any) (any, error) {
	if stamp, ok := value.(*time.Time); ok {
		if stamp == nil {
			return nil, nil
		}
		return *stamp, nil
	}
	return value, nil
}

package op_test

import (
	"testing"

	_ "github.com/alist-org/alist/v3/drivers"
	"github.com/alist-org/alist/v3/internal/op"
)

func TestDriverItemsMap(t *testing.T) {
	itemsMap := op.GetDriverInfoMap()
	if len(itemsMap) != 0 {
		t.Logf("driverInfoMap: %v", itemsMap)
	} else {
		t.Errorf("expected driverInfoMap not empty, but got empty")
	}
}

func TestAliyunDriveOpenIsRegistered(t *testing.T) {
	constructor, err := op.GetDriver("AliyunDriveOpen")
	if err != nil {
		t.Fatal(err)
	}
	if constructor().Config().Name != "AliyunDriveOpen" {
		t.Fatal("incorrect registered driver")
	}
}

package ppmd_test

import (
	"io"
	"testing"

	"recursiveai.org/go/onearchive/ppmd"
)

func TestLevelParamsRange(t *testing.T) {
	for level, ok := range map[int]bool{-1: false, 0: true, 1: true, 9: true, 10: false} {
		for _, v := range []ppmd.Variant{ppmd.VariantH, ppmd.VariantI} {
			_, err := ppmd.NewWriter(io.Discard, ppmd.LevelParams(v, level).ForSize(100))
			if (err == nil) != ok {
				t.Errorf("variant %v level %d: %v", v, level, err)
			}
		}
	}
}

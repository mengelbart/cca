package eval

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/mengelbart/cca/eval/internal/media"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// encoderSeed returns the encoder seed from $NETSIM_SEED, 1 if it is not set.
func encoderSeed(t *testing.T) int64 {
	t.Helper()
	v := os.Getenv("NETSIM_SEED")
	if v == "" {
		return 1
	}
	n, err := strconv.ParseInt(v, 10, 64)
	require.NoError(t, err)
	return n
}

// writeRecording writes the CSV files of rec to $NETSIM_OUT, or to a
// temporary directory if it is not set, prefixed with the test name.
func writeRecording(t *testing.T, rec *media.Recorder) {
	t.Helper()
	dir := os.Getenv("NETSIM_OUT")
	if dir == "" {
		dir = t.TempDir()
	}
	assert.NoError(t, rec.WriteCSV(dir, strings.ReplaceAll(t.Name(), "/", "_")))
}

package ownjobs

import (
	"errors"
	"io"
	"os"
	"slices"
)

// captureLimit is how much of one output is kept. An attempt decides what it
// prints, and must not fill this process's memory or the disk with it.
const captureLimit = 256 << 20

var errCut = errors.New("the output was too long and is cut short")

// capture is a file that a command's output goes to.
type capture struct {
	file *os.File
	size int64 // written so far
	left int64 // how much more fits
	cut  bool  // there was more
}

// tempCapture is a capture whose file has no name, so that nothing is left of
// it once it is closed.
func tempCapture(limit int64) (*capture, error) {
	file, err := os.CreateTemp("", "own-jobs-output-")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(file.Name()); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return &capture{file: file, left: limit}, nil
}

// Write takes all of p, so that the command can go on, and keeps what fits.
func (c *capture) Write(p []byte) (int, error) {
	n, err := c.file.Write(p[:min(int64(len(p)), c.left)])
	c.size += int64(n)
	c.left -= int64(n)
	if err != nil {
		return n, err
	}
	c.cut = c.cut || n < len(p)
	return len(p), nil
}

// reader starts at the beginning. If the output was cut short it ends in
// errCut, so that no one takes a part for the whole.
func (c *capture) reader() io.Reader {
	kept := io.NewSectionReader(c.file, 0, c.size)
	if c.cut {
		return io.MultiReader(kept, cutReader{})
	}
	return kept
}

type cutReader struct{}

func (cutReader) Read([]byte) (int, error) { return 0, errCut }

// ending keeps the end of an output that only a person will read.
type ending struct{ text []byte }

const endingSize = 64 << 10

func (e *ending) Write(p []byte) (int, error) {
	e.text = append(e.text, p[max(0, len(p)-endingSize):]...)
	if len(e.text) > 2*endingSize {
		e.text = slices.Clone(e.text[len(e.text)-endingSize:])
	}
	return len(p), nil
}

// smallFile reads a file of the attempt's that has no reason to be long.
func smallFile(root *os.Root, name string) ([]byte, error) {
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err == nil && len(data) > limit {
		return nil, errCut
	}
	return data, err
}

package clipboard

// ContentKind identifies the type of content currently on the clipboard.
type ContentKind string

const (
	ContentEmpty ContentKind = ""
	ContentText  ContentKind = "text"
	ContentImage ContentKind = "image"
	ContentFiles ContentKind = "files"
)

// Content holds a typed snapshot read from the clipboard.
type Content struct {
	Kind     ContentKind
	Text     string
	PNGBytes []byte
	Files    []string
	Hash     string
}

// Writer abstracts clipboard writes for the receiver.
type Writer interface {
	WriteText(text string) error
	WriteImageDIB(imgBytes []byte) error
	WriteFiles(paths []string) error
}

// ImageFileWriter lets a native clipboard load one image from its final path
// without a second copy or image conversion in Go. Implementations monitoring
// native clipboard changes should ignore their own image writes.
type ImageFileWriter interface {
	WriteImageFile(path string) error
}

// Reader abstracts clipboard reads.
type Reader interface {
	Read() (Content, error)
}

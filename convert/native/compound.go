package native

import (
	"bytes"
	"encoding/binary"
	"io"
	"unicode/utf16"

	"github.com/richardlehane/mscfb"
	"golang.org/x/text/encoding/charmap"
)

// compoundMagic starts the container of the old formats of Office, and of the
// documents with a password of the new ones.
var compoundMagic = []byte("\xd0\xcf\x11\xe0")

// compound returns the streams of a container that have one of these names, in
// its root. The others are embedded documents.
func compound(data []byte, names ...string) (map[string][]byte, error) {
	container, err := mscfb.New(bytes.NewReader(data))
	if err != nil {
		return nil, unreadable("broken file")
	}

	streams := map[string][]byte{}
	for _, file := range container.File {
		if len(file.Path) > 0 || file.FileInfo().IsDir() {
			continue
		}
		if file.Name == "EncryptedPackage" {
			return nil, unreadable("protected by a password")
		}
		for _, name := range names {
			if file.Name != name {
				continue
			}
			// The size written in a broken file may be anything.
			stream, err := io.ReadAll(io.LimitReader(file, int64(len(data))))
			if err != nil && len(stream) == 0 {
				return nil, unreadable("broken file")
			}
			streams[name] = stream
		}
	}

	return streams, nil
}

// The numbers of a broken file point anywhere: these readers give zero, or
// less than asked, past the end.

func span(b []byte, at, size int) []byte {
	if at < 0 || size <= 0 || at >= len(b) {
		return nil
	}

	return b[at:min(at+size, len(b))]
}

func u8(b []byte, at int) int {
	if s := span(b, at, 1); len(s) == 1 {
		return int(s[0])
	}

	return 0
}

func u16(b []byte, at int) int {
	if s := span(b, at, 2); len(s) == 2 {
		return int(binary.LittleEndian.Uint16(s))
	}

	return 0
}

func u32(b []byte, at int) int {
	if s := span(b, at, 4); len(s) == 4 {
		return int(binary.LittleEndian.Uint32(s))
	}

	return 0
}

// wide reads a text in UTF-16.
func wide(b []byte) string {
	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(b[2*i:])
	}

	return utf16Text(units)
}

func utf16Text(units []uint16) string { return string(utf16.Decode(units)) }

// narrow reads a text of one byte for each character, in the encoding of
// Windows in Western Europe.
func narrow(b []byte) string {
	text, err := charmap.Windows1252.NewDecoder().Bytes(b)
	if err != nil {
		return ""
	}

	return string(text)
}

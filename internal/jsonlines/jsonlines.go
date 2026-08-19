package jsonlines

import "bytes"

type Line struct {
	Number  int
	Content []byte
	Ending  []byte
}

func Split(data []byte) []Line {
	if len(data) == 0 {
		return nil
	}
	lines := make([]Line, 0, bytes.Count(data, []byte{'\n'})+1)
	start := 0
	number := 1
	for start < len(data) {
		index := bytes.IndexByte(data[start:], '\n')
		if index < 0 {
			lines = append(lines, Line{Number: number, Content: data[start:]})
			break
		}
		end := start + index
		contentEnd := end
		ending := []byte{'\n'}
		if contentEnd > start && data[contentEnd-1] == '\r' {
			contentEnd--
			ending = []byte{'\r', '\n'}
		}
		lines = append(lines, Line{Number: number, Content: data[start:contentEnd], Ending: ending})
		start = end + 1
		number++
	}
	return lines
}

func Join(lines []Line) []byte {
	var result bytes.Buffer
	for _, line := range lines {
		result.Write(line.Content)
		result.Write(line.Ending)
	}
	return result.Bytes()
}

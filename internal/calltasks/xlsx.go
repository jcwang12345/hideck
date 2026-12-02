package calltasks

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
)

const MaxWorkbookBytes = 4 << 20

type cellText struct {
	Text string   `xml:"t"`
	Runs []string `xml:"r>t"`
}

func (t cellText) value() string { return t.Text + strings.Join(t.Runs, "") }

// ReadWorkbook imports the first worksheet of an .xlsx file. Headers may use
// external_id / phone or their Chinese equivalents.
func ReadWorkbook(data []byte) ([]Row, error) {
	if len(data) > MaxWorkbookBytes {
		return nil, ErrInvalid
	}
	book, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("%w，请上传 Excel .xlsx 文件", ErrInvalid)
	}
	read := func(name string, dst any, optional bool) error {
		entry, err := book.Open(name)
		if err != nil {
			if optional {
				return nil
			}
			return err
		}
		defer entry.Close()
		// Limit expanded content as well as upload size.
		payload, err := io.ReadAll(io.LimitReader(entry, (16<<20)+1))
		if err != nil {
			return err
		}
		if len(payload) > 16<<20 {
			return ErrInvalid
		}
		return xml.Unmarshal(payload, dst)
	}
	var workbook struct {
		Sheets []struct {
			ID string `xml:"id,attr"`
		} `xml:"sheets>sheet"`
	}
	var links struct {
		Relationships []struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
			Mode   string `xml:"TargetMode,attr"`
		} `xml:"Relationship"`
	}
	invalidBook := fmt.Errorf("%w，无法读取 .xlsx 的第一张表", ErrInvalid)
	if read("xl/workbook.xml", &workbook, false) != nil || len(workbook.Sheets) == 0 ||
		read("xl/_rels/workbook.xml.rels", &links, false) != nil {
		return nil, invalidBook
	}
	var worksheet string
	for _, link := range links.Relationships {
		if link.ID == workbook.Sheets[0].ID && link.Mode != "External" {
			if strings.HasPrefix(link.Target, "/") {
				worksheet = path.Clean(strings.TrimPrefix(link.Target, "/"))
			} else {
				worksheet = path.Join("xl", link.Target)
			}
			break
		}
	}
	if !strings.HasPrefix(worksheet, "xl/worksheets/") {
		return nil, invalidBook
	}
	var shared struct {
		Text []cellText `xml:"si"`
	}
	if read("xl/sharedStrings.xml", &shared, true) != nil {
		return nil, invalidBook
	}
	var table struct {
		Rows []struct {
			Cells []struct {
				Ref     string   `xml:"r,attr"`
				Type    string   `xml:"t,attr"`
				Value   string   `xml:"v"`
				Inline  cellText `xml:"is"`
				Formula *string  `xml:"f"`
			} `xml:"c"`
		} `xml:"sheetData>row"`
	}
	if read(worksheet, &table, false) != nil {
		return nil, invalidBook
	}
	var idColumn, phoneColumn string
	header := false
	rows := make([]Row, 0)
	for rowIndex, row := range table.Rows {
		values := map[string]string{}
		for index, cell := range row.Cells {
			column := strings.TrimRight(cell.Ref, "0123456789")
			if column == "" {
				column = strconv.Itoa(index)
			}
			if header && column != idColumn && column != phoneColumn {
				continue
			}
			value := cell.Value
			if cell.Formula != nil {
				return nil, fmt.Errorf("%w，第 %d 行请填写文本或数字，避免使用公式", ErrInvalid, rowIndex+1)
			}
			switch cell.Type {
			case "s":
				position, err := strconv.Atoi(cell.Value)
				if err != nil || position < 0 || position >= len(shared.Text) {
					return nil, invalidBook
				}
				value = shared.Text[position].value()
			case "inlineStr":
				value = cell.Inline.value()
			}
			if value = strings.TrimSpace(value); value != "" {
				values[column] = value
			}
		}
		if len(values) == 0 {
			continue
		}
		if !header {
			for column, label := range values {
				switch strings.ToLower(label) {
				case "external_id", "标识", "任务标识":
					if idColumn != "" {
						return nil, invalidBook
					}
					idColumn = column
				case "phone", "手机号", "电话号码":
					if phoneColumn != "" {
						return nil, invalidBook
					}
					phoneColumn = column
				}
			}
			if idColumn == "" || phoneColumn == "" {
				return nil, fmt.Errorf("%w，首行需要「标识」和「手机号」两列", ErrInvalid)
			}
			header = true
			continue
		}
		rows = append(rows, Row{ExternalID: values[idColumn], Phone: values[phoneColumn]})
		if len(rows) > MaxRows {
			return nil, fmt.Errorf("%w，单批最多 %d 条", ErrInvalid, MaxRows)
		}
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w，Excel 中没有任务记录", ErrInvalid)
	}
	return rows, nil
}

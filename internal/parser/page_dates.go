package parser

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/SEObserver/crawlobserver/internal/htmlutil"
)

var pageDateLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02T15:04:05-0700",
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02",
}

func extractPageDates(doc *goquery.Document, jsonLDBlocks []string) (*time.Time, *time.Time, string, string, string) {
	published := extractJSONLDDate(jsonLDBlocks, "datePublished")
	modified := extractJSONLDDateSignal(jsonLDBlocks, "dateModified")

	if published == nil {
		published = extractMetaDate(doc, "article:published_time", "datePublished")
	}
	if modified.at == nil {
		modified = extractMetaDateSignal(doc, "article:modified_time", "og:updated_time", "dateModified")
	}
	return published, modified.at, modified.source, modified.precision, modified.provenance
}

type pageDateSignal struct {
	at         *time.Time
	source     string
	precision  string
	provenance string
}

func extractJSONLDDate(blocks []string, key string) *time.Time {
	for _, block := range blocks {
		var value any
		if err := json.Unmarshal([]byte(block), &value); err != nil {
			continue
		}
		if date := findJSONLDDate(value, key); date != nil {
			return date
		}
	}
	return nil
}

func extractJSONLDDateSignal(blocks []string, key string) pageDateSignal {
	for index, block := range blocks {
		var value any
		if err := json.Unmarshal([]byte(block), &value); err != nil {
			continue
		}
		if date, precision, matchedKey := findJSONLDDateSignal(value, key); date != nil {
			return pageDateSignal{
				at:         date,
				source:     "json_ld",
				precision:  precision,
				provenance: "json_ld[" + strconv.Itoa(index+1) + "]." + matchedKey,
			}
		}
	}
	return pageDateSignal{}
}

func findJSONLDDateSignal(value any, key string) (*time.Time, string, string) {
	switch typed := value.(type) {
	case map[string]any:
		for candidateKey, candidateValue := range typed {
			if strings.EqualFold(candidateKey, key) {
				if date, precision := dateSignalFromJSONValue(candidateValue); date != nil {
					return date, precision, candidateKey
				}
			}
		}
		keys := make([]string, 0, len(typed))
		for candidateKey := range typed {
			keys = append(keys, candidateKey)
		}
		sort.Strings(keys)
		for _, candidateKey := range keys {
			if date, precision, matchedKey := findJSONLDDateSignal(typed[candidateKey], key); date != nil {
				return date, precision, matchedKey
			}
		}
	case []any:
		for _, item := range typed {
			if date, precision, matchedKey := findJSONLDDateSignal(item, key); date != nil {
				return date, precision, matchedKey
			}
		}
	}
	return nil, "", ""
}

func dateSignalFromJSONValue(value any) (*time.Time, string) {
	switch typed := value.(type) {
	case string:
		date := parsePageDate(typed)
		if date == nil {
			return nil, ""
		}
		return date, pageDatePrecision(typed)
	case []any:
		for _, item := range typed {
			if date, precision := dateSignalFromJSONValue(item); date != nil {
				return date, precision
			}
		}
	}
	return nil, ""
}

func findJSONLDDate(value any, key string) *time.Time {
	switch typed := value.(type) {
	case map[string]any:
		for candidateKey, candidateValue := range typed {
			if strings.EqualFold(candidateKey, key) {
				if date := dateFromJSONValue(candidateValue); date != nil {
					return date
				}
			}
		}
		keys := make([]string, 0, len(typed))
		for candidateKey := range typed {
			keys = append(keys, candidateKey)
		}
		sort.Strings(keys)
		for _, candidateKey := range keys {
			if date := findJSONLDDate(typed[candidateKey], key); date != nil {
				return date
			}
		}
	case []any:
		for _, item := range typed {
			if date := findJSONLDDate(item, key); date != nil {
				return date
			}
		}
	}
	return nil
}

func dateFromJSONValue(value any) *time.Time {
	switch typed := value.(type) {
	case string:
		return parsePageDate(typed)
	case []any:
		for _, item := range typed {
			if date := dateFromJSONValue(item); date != nil {
				return date
			}
		}
	}
	return nil
}

func extractMetaDate(doc *goquery.Document, names ...string) *time.Time {
	for _, name := range names {
		var date *time.Time
		doc.Find("meta").EachWithBreak(func(_ int, selection *goquery.Selection) bool {
			for _, attrName := range []string{"property", "name", "itemprop"} {
				attrValue, _ := htmlutil.Attr(selection, attrName)
				if !strings.EqualFold(strings.TrimSpace(attrValue), name) {
					continue
				}
				content, _ := htmlutil.Attr(selection, "content")
				date = parsePageDate(content)
				if date != nil {
					return false
				}
			}
			return true
		})
		if date != nil {
			return date
		}
	}
	return nil
}

func extractMetaDateSignal(doc *goquery.Document, names ...string) pageDateSignal {
	for _, name := range names {
		var signal pageDateSignal
		doc.Find("meta").EachWithBreak(func(_ int, selection *goquery.Selection) bool {
			for _, attrName := range []string{"property", "name", "itemprop"} {
				attrValue, _ := htmlutil.Attr(selection, attrName)
				if !strings.EqualFold(strings.TrimSpace(attrValue), name) {
					continue
				}
				content, _ := htmlutil.Attr(selection, "content")
				date := parsePageDate(content)
				if date != nil {
					signal = pageDateSignal{
						at:         date,
						source:     "meta",
						precision:  pageDatePrecision(content),
						provenance: "meta." + attrName + "=" + strings.TrimSpace(attrValue),
					}
					return false
				}
			}
			return true
		})
		if signal.at != nil {
			return signal
		}
	}
	return pageDateSignal{}
}

func pageDatePrecision(value string) string {
	if strings.ContainsAny(strings.TrimSpace(value), "Tt ") {
		return "datetime"
	}
	return "date"
}

func parsePageDate(value string) *time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	for _, layout := range pageDateLayouts {
		parsed, err := time.Parse(layout, value)
		if err == nil {
			utc := parsed.UTC()
			return &utc
		}
	}
	return nil
}

package gb28181

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"streambridge/internal/config"
)

type command struct {
	XMLName   xml.Name
	CmdType   string `xml:"CmdType"`
	SN        string `xml:"SN"`
	DeviceID  string `xml:"DeviceID"`
	Namespace string `xml:"xmlns,attr"`
}

func decodeMANSCDP(body []byte, value any) error {
	decoder := xml.NewDecoder(bytes.NewReader(body))
	decoder.CharsetReader = func(label string, input io.Reader) (io.Reader, error) {
		// Many platforms declare a GB encoding even for ASCII-only control
		// and catalog queries. That subset has identical bytes in UTF-8.
		switch strings.ToUpper(label) {
		case "GB2312", "GBK", "GB18030":
			for _, b := range body {
				if b >= utf8.RuneSelf {
					return nil, fmt.Errorf("non-ASCII MANSCDP text requires UTF-8")
				}
			}
			return input, nil
		default:
			return nil, fmt.Errorf("unsupported MANSCDP encoding")
		}
	}
	if err := decoder.Decode(value); err != nil {
		return err
	}
	// Decode stops after the first root element. A MESSAGE carries exactly
	// one document; a second action must not be silently discarded.
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch v := token.(type) {
		case xml.Comment, xml.ProcInst:
			continue
		case xml.CharData:
			if len(bytes.TrimSpace(v)) == 0 {
				continue
			}
		}
		return fmt.Errorf("unexpected content after MANSCDP root")
	}
}

func parseCommand(body []byte) (command, error) {
	var value command
	if err := decodeMANSCDP(body, &value); err != nil {
		return command{}, err
	}
	if value.XMLName.Local != "Query" && value.XMLName.Local != "Notify" && value.XMLName.Local != "Control" {
		return command{}, fmt.Errorf("unexpected MANSCDP root element")
	}
	if value.XMLName.Space != "" || value.Namespace != "" {
		return command{}, fmt.Errorf("MANSCDP namespace is not supported")
	}
	if strings.TrimSpace(value.CmdType) == "" || strings.TrimSpace(value.SN) == "" || strings.TrimSpace(value.DeviceID) == "" {
		return command{}, fmt.Errorf("MANSCDP command is missing CmdType, SN, or DeviceID")
	}
	return value, nil
}

func keepaliveXML(target config.Platform) []byte {
	now := time.Now().Unix()
	return []byte(fmt.Sprintf("<?xml version=\"1.0\"?>\n<Notify>\n"+
		"<CmdType>Keepalive</CmdType>\n<SN>%d</SN>\n"+
		"<DeviceID>%s</DeviceID>\n<Status>OK</Status>\n"+
		"<Info>OK</Info>\n</Notify>", now, xmlEscape(target.DeviceID)))
}

func catalogXML(target config.Platform, sn string, ptzEnabled bool, virtual ...Channel) []byte {
	return catalogPageXML(target, sn, ptzEnabled, virtual, 0, len(virtual)+1)
}

func catalogPageXML(target config.Platform, sn string, ptzEnabled bool, virtual []Channel, first, count int) []byte {
	if sn == "" {
		sn = strconv.FormatInt(time.Now().Unix(), 10)
	}
	ptzType := 0
	if ptzEnabled {
		ptzType = 1
	}
	var response bytes.Buffer
	fmt.Fprintf(&response, "<?xml version=\"1.0\"?>\n<Response>\n"+
		"<CmdType>Catalog</CmdType>\n<SN>%s</SN>\n"+
		"<DeviceID>%s</DeviceID>\n<SumNum>%d</SumNum>\n<DeviceList Num=\"%d\">\n", xmlEscape(sn), xmlEscape(target.DeviceID), len(virtual)+1, count)
	item := func(id, name string, ptzType int) {
		if name == "" {
			name = id
		}
		fmt.Fprintf(&response, "<Item>\n<DeviceID>%s</DeviceID>\n<Name>%s</Name>\n"+
			"<Manufacturer>StreamBridge</Manufacturer>\n<Status>ON</Status>\n<Encode>ON</Encode>\n"+
			"<Info><PTZType>%d</PTZType></Info>\n</Item>\n", xmlEscape(id), xmlEscape(name), ptzType)
	}
	for i := first; i < first+count; i++ {
		if i == 0 {
			item(target.ChannelID, target.Name, ptzType)
		} else {
			channel := virtual[i-1]
			item(channel.ID, channel.Name, 0)
		}
	}
	response.WriteString("</DeviceList>\n</Response>")
	return response.Bytes()
}

func xmlEscape(value string) string {
	var buf bytes.Buffer
	xml.EscapeText(&buf, []byte(value))
	return buf.String()
}

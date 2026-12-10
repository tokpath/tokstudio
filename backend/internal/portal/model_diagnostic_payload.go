package portal

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const modelDiagnosticSniffSize = 512

var (
	errModelDiagnosticPayload = errors.New("invalid model diagnostic payload")
	modelDiagnosticFieldFold  = strings.NewReplacer("_", "", "-", "", "[", "", "]", "")
	modelDiagnosticURI        = regexp.MustCompile(`(?i)\b(?:(?:https?|ftp|gs|s3|file|az|ipfs)://[^\s<>"']+|blob:[^\s<>"']+|data:[^\s<>"']*,[^\s<>"']*)`)
	modelDiagnosticAuth       = regexp.MustCompile(`(?im)^[\t ]*(?:(?:authorization|proxy-authorization|x-api-key|x-goog-api-key|cookie|set-cookie)[\t ]*:[^\r\n]*|bearer[\t ]+[A-Za-z0-9._~+/-]{16,}={0,2}[\t ]*$)`)
)

type modelDiagnosticAttachment struct {
	Kind             string `json:"kind"`
	DeclaredMIMEType string `json:"declared_mime_type,omitempty"`
	DetectedMIMEType string `json:"detected_mime_type,omitempty"`
	SizeBytes        *int64 `json:"size_bytes,omitempty"`
}

// modelDiagnosticPayload keeps the original JSON tokens other than the spans
// replaced with safe attachment or credential metadata. It can return raw
// unchanged. Malformed input returns only a fixed error, never parser context.
func modelDiagnosticPayload(contentType string, raw []byte) ([]byte, error) {
	// The HTTP handler supplies the parsed form without duplicating uploads.
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(contentType)), "multipart/") {
		return nil, errModelDiagnosticPayload
	}
	return modelDiagnosticJSON(raw, modelDiagnosticField{})
}

func modelDiagnosticJSON(raw []byte, field modelDiagnosticField) ([]byte, error) {
	// jsontext reads directly from a bytes.Buffer. Reading each raw token lets
	// the scanner inspect a large attachment without copying it out of raw.
	payload := modelDiagnosticJSONPayload{
		decoder: jsontext.NewDecoder(bytes.NewBuffer(raw), jsontext.AllowDuplicateNames(true)),
		raw:     raw,
	}
	if payload.value(field) != nil {
		return nil, errModelDiagnosticPayload
	}
	if _, err := payload.decoder.ReadToken(); err != io.EOF {
		return nil, errModelDiagnosticPayload
	}
	if payload.output == nil {
		return raw, nil
	}
	return append(payload.output, raw[payload.copied:]...), nil
}

type modelDiagnosticJSONPayload struct {
	decoder *jsontext.Decoder
	raw     []byte
	output  []byte
	copied  int
}

type modelDiagnosticField struct {
	redact            bool
	attachment        bool
	mediaObject       bool
	mimeType          bool
	jsonText          bool
	toolDefinition    bool
	schema            bool
	schemaProperties  bool
	redactSchemaValue bool
}

func modelDiagnosticRole(name string, parent modelDiagnosticField) modelDiagnosticField {
	name = modelDiagnosticFieldFold.Replace(strings.ToLower(name))
	if parent.schema {
		switch name {
		case "properties", "patternproperties", "$defs", "definitions", "dependentschemas":
			return modelDiagnosticField{schemaProperties: true, redactSchemaValue: parent.redactSchemaValue}
		case "items", "prefixitems", "oneof", "allof", "anyof", "not", "if", "then", "else", "contains", "additionalproperties", "unevaluatedproperties", "propertynames":
			return modelDiagnosticField{schema: true, redactSchemaValue: parent.redactSchemaValue}
		case "default", "example", "examples", "const", "enum":
			return modelDiagnosticField{redact: parent.redactSchemaValue}
		}
	}
	switch name {
	case "authorization", "proxyauthorization", "authentication", "auth", "apikey", "xapikey", "xgoogapikey",
		"openaiapikey", "anthropicapikey", "geminiapikey", "googleapikey", "providerapikey",
		"accesstoken", "refreshtoken", "idtoken", "authtoken", "apitoken", "oauthtoken", "bearertoken", "sessiontoken", "token",
		"clientsecret", "secret", "secretkey", "password", "credential", "credentials", "privatekey", "encryptionkey",
		"cookie", "setcookie", "headers", "requestheaders", "responseheaders", "httpheaders", "extraheaders",
		"signature", "xamzsignature", "xamzsecuritytoken", "xgoogsignature", "sig",
		"filename", "filenames", "fileid", "imagefileid", "audioid", "videoid":
		return modelDiagnosticField{redact: true}
	case "file", "files", "filedata", "fileurl", "fileuri", "filebytes", "inputfile", "inputfiles",
		"image", "images", "imageurl", "imageuri", "imagedata", "imagebytes", "inputimage", "inputimages",
		"referenceimage", "referenceimages", "inputreference", "mask", "imagemask", "inputimagemask",
		"audio", "audiourl", "audiouri", "audiodata", "audiobytes", "inputaudio",
		"video", "videos", "videourl", "videouri", "videodata", "videobytes", "inputvideo",
		"document", "documents", "attachment", "attachments", "attachmenturl", "downloadurl", "uploadurl", "signedurl", "presignedurl",
		"inlinedata", "b64json", "base64", "bytesbase64encoded":
		return modelDiagnosticField{attachment: true, mediaObject: true}
	case "source":
		// Claude sources hold the document or media payload under data or url.
		return modelDiagnosticField{mediaObject: true}
	case "url", "uri":
		return modelDiagnosticField{attachment: parent.mediaObject}
	case "data", "bytes", "payload", "content":
		return modelDiagnosticField{attachment: parent.mediaObject, mediaObject: parent.mediaObject}
	case "mimetype", "mediatype", "filetype", "contenttype":
		return modelDiagnosticField{mimeType: parent.mediaObject}
	case "tools":
		return modelDiagnosticField{toolDefinition: true}
	case "function", "functiondeclarations":
		return modelDiagnosticField{toolDefinition: parent.toolDefinition}
	case "parameters", "inputschema", "parametersjsonschema":
		return modelDiagnosticField{jsonText: true, schema: parent.toolDefinition}
	case "arguments", "functionarguments":
		return modelDiagnosticField{jsonText: true}
	default:
		return modelDiagnosticField{}
	}
}

func (p *modelDiagnosticJSONPayload) value(field modelDiagnosticField) error {
	kind := p.decoder.PeekKind()
	if field.redact {
		value, err := p.decoder.ReadValue()
		if err == nil {
			p.replace(len(value), []byte(`"[REDACTED]"`))
		}
		return err
	}
	switch kind {
	case '{':
		return p.object(field)
	case '[':
		return p.array(field)
	case '"':
		value, err := p.decoder.ReadValue()
		if err != nil {
			return err
		}
		text, err := modelDiagnosticUnquote(value)
		if err != nil {
			return err
		}
		if replacement := modelDiagnosticText(text, field); replacement != nil {
			p.replace(len(value), replacement)
		}
		return nil
	default:
		_, err := p.decoder.ReadValue()
		return err
	}
}

func (p *modelDiagnosticJSONPayload) object(field modelDiagnosticField) error {
	if _, err := p.decoder.ReadToken(); err != nil {
		return err
	}
	for p.decoder.PeekKind() == '"' {
		name, err := p.decoder.ReadToken()
		if err != nil {
			return err
		}
		child := modelDiagnosticRole(name.String(), field)
		if field.schemaProperties {
			// Within a recognized schema, a property name describes an input.
			// Example and default values of sensitive properties remain private.
			switch p.decoder.PeekKind() {
			case '{', 't', 'f':
				child = modelDiagnosticField{schema: true, redactSchemaValue: field.redactSchemaValue || child.redact || child.attachment}
			}
		}
		if err := p.value(child); err != nil {
			return err
		}
	}
	_, err := p.decoder.ReadToken()
	return err
}

func (p *modelDiagnosticJSONPayload) array(field modelDiagnosticField) error {
	if _, err := p.decoder.ReadToken(); err != nil {
		return err
	}
	if field.attachment && p.decoder.PeekKind() == '0' {
		return p.byteArray()
	}
	for kind := p.decoder.PeekKind(); kind != ']' && kind != 0; kind = p.decoder.PeekKind() {
		if err := p.value(field); err != nil {
			return err
		}
	}
	_, err := p.decoder.ReadToken()
	return err
}

// A JSON byte slice is also accepted by some of the normal model decoders as
// an array of integers. Retain at most a MIME-sniffing prefix of such uploads.
func (p *modelDiagnosticJSONPayload) byteArray() error {
	start := p.decoder.InputOffset() - 1
	var prefix [modelDiagnosticSniffSize]byte
	var size int64
	validBytes := true
	for kind := p.decoder.PeekKind(); kind != ']' && kind != 0; kind = p.decoder.PeekKind() {
		value, err := p.decoder.ReadValue()
		if err != nil {
			return err
		}
		validBytes = validBytes && len(value) <= 3
		if validBytes {
			b, err := strconv.ParseUint(string(value), 10, 8)
			validBytes = err == nil
			if validBytes && size < int64(len(prefix)) {
				prefix[size] = byte(b)
			}
		}
		size++
	}
	if _, err := p.decoder.ReadToken(); err != nil {
		return err
	}
	attachment := modelDiagnosticAttachment{Kind: "bytes"}
	if validBytes {
		attachment.SizeBytes = &size
		attachment.DetectedMIMEType = modelDiagnosticDetectMIME(prefix[:min(size, int64(len(prefix)))])
	}
	p.replace(int(p.decoder.InputOffset()-start), modelDiagnosticMarshal(attachment))
	return nil
}

func (p *modelDiagnosticJSONPayload) replace(length int, replacement []byte) {
	end := int(p.decoder.InputOffset())
	p.output = append(p.output, p.raw[p.copied:end-length]...)
	p.output = append(p.output, replacement...)
	p.copied = end
}

func modelDiagnosticUnquote(value []byte) ([]byte, error) {
	if bytes.IndexByte(value, '\\') == -1 {
		return value[1 : len(value)-1], nil
	}
	return jsontext.AppendUnquote(nil, value)
}

func modelDiagnosticText(text []byte, field modelDiagnosticField) []byte {
	if field.redact {
		return []byte(`"[REDACTED]"`)
	}
	trimmed := bytes.TrimSpace(text)
	if len(trimmed) == 0 {
		return nil
	}
	if field.jsonText && (trimmed[0] == '{' || trimmed[0] == '[') {
		clean, err := modelDiagnosticJSON(text, modelDiagnosticField{schema: field.schema})
		if err != nil {
			size := int64(len(text))
			return modelDiagnosticMarshal(modelDiagnosticAttachment{Kind: "invalid_json", SizeBytes: &size})
		}
		if !bytes.Equal(text, clean) {
			return modelDiagnosticMarshal(string(clean))
		}
		return nil
	}
	if field.mimeType {
		declared := modelDiagnosticDeclaredMIME(string(trimmed))
		if declared == "" {
			return []byte(`"[REDACTED]"`)
		}
		if !bytes.Equal(text, []byte(declared)) {
			return modelDiagnosticMarshal(declared)
		}
		return nil
	}
	if len(trimmed) >= len("data:") && bytes.EqualFold(trimmed[:len("data:")], []byte("data:")) {
		uri := trimmed[len("data:"):]
		if field.attachment || modelDiagnosticIsDataURI(uri) && bytes.IndexAny(uri, " \t\r\n") == -1 {
			return modelDiagnosticMarshal(modelDiagnosticDataURI(uri))
		}
	}
	if bytes.IndexByte(trimmed, ':') >= 0 {
		if span := modelDiagnosticURI.FindIndex(trimmed); span != nil {
			if field.attachment || span[0] == 0 && span[1] == len(trimmed) && modelDiagnosticPrivateURI(trimmed) {
				return modelDiagnosticMarshal(modelDiagnosticAttachment{Kind: "url"})
			}
			changed := false
			clean := modelDiagnosticURI.ReplaceAllFunc(text, func(reference []byte) []byte {
				if modelDiagnosticPrivateURI(reference) {
					changed = true
					return []byte("[reference omitted]")
				}
				return reference
			})
			if changed {
				return modelDiagnosticMarshal(string(modelDiagnosticAuth.ReplaceAll(clean, []byte("[REDACTED]"))))
			}
		}
	}
	if trimmed[0] == '/' && (field.attachment || modelDiagnosticPrivateHTTPURI(trimmed, false)) {
		return modelDiagnosticMarshal(modelDiagnosticAttachment{Kind: "url"})
	}
	startsBearer := len(trimmed) >= 7 && bytes.EqualFold(trimmed[:6], []byte("bearer"))
	if !field.attachment && (bytes.IndexAny(text, ":\n") >= 0 || startsBearer) && modelDiagnosticAuth.Match(text) {
		return modelDiagnosticMarshal(string(modelDiagnosticAuth.ReplaceAll(text, []byte("[REDACTED]"))))
	}
	if field.attachment || len(trimmed) >= 8 {
		if size, detected, ok := modelDiagnosticBase64(trimmed, false); ok && (field.attachment || modelDiagnosticRecognizesMedia(detected)) {
			return modelDiagnosticMarshal(modelDiagnosticAttachment{Kind: "base64", DetectedMIMEType: detected, SizeBytes: &size})
		}
	}
	if field.attachment {
		return modelDiagnosticMarshal(modelDiagnosticAttachment{Kind: "attachment"})
	}
	return nil
}

func modelDiagnosticPrivateURI(reference []byte) bool {
	reference = bytes.TrimRight(reference, ".,;!?)]}")
	scheme, rest, _ := bytes.Cut(reference, []byte(":"))
	if !bytes.EqualFold(scheme, []byte("http")) && !bytes.EqualFold(scheme, []byte("https")) {
		return true
	}
	return modelDiagnosticPrivateHTTPURI(bytes.TrimPrefix(rest, []byte("//")), true)
}

func modelDiagnosticPrivateHTTPURI(reference []byte, hasHost bool) bool {
	path, query, hasQuery := bytes.Cut(reference, []byte("?"))
	path, fragment, _ := bytes.Cut(path, []byte("#"))
	if hasHost || bytes.HasPrefix(path, []byte("//")) {
		authority, afterHost, _ := bytes.Cut(bytes.TrimPrefix(path, []byte("//")), []byte("/"))
		if bytes.IndexByte(authority, '@') >= 0 {
			return true
		}
		path = afterHost
	}
	if (hasQuery && modelDiagnosticSignedQuery(query)) || modelDiagnosticSignedQuery(fragment) {
		return true
	}
	if dot := bytes.LastIndexByte(path, '.'); dot >= 0 && len(path)-dot <= 8 {
		switch strings.ToLower(string(path[dot:])) {
		case ".png", ".jpg", ".jpeg", ".jpe", ".gif", ".webp", ".svg", ".bmp", ".tiff", ".avif", ".heic",
			".mp3", ".wav", ".m4a", ".aac", ".ogg", ".opus", ".flac", ".mp4", ".mov", ".webm", ".mkv",
			".pdf", ".docx", ".xlsx", ".pptx", ".zip", ".gz", ".tar":
			return true
		}
	}
	return false
}

func modelDiagnosticSignedQuery(query []byte) bool {
	for len(query) > 0 {
		var parameter []byte
		parameter, query, _ = bytes.Cut(query, []byte("&"))
		key, _, hasValue := bytes.Cut(parameter, []byte("="))
		if !hasValue || len(key) > 128 {
			continue
		}
		name, err := url.QueryUnescape(string(key))
		if err != nil {
			continue
		}
		name = modelDiagnosticFieldFold.Replace(strings.ToLower(name))
		switch name {
		case "sig", "signature", "key", "apikey", "token", "accesstoken", "authtoken", "password", "credential", "auth", "policy",
			"keypairid", "awsaccesskeyid", "download", "attachment":
			return true
		}
		if strings.HasPrefix(name, "xamz") || strings.HasPrefix(name, "xgoog") {
			return true
		}
	}
	return false
}

func modelDiagnosticRecognizesMedia(detected string) bool {
	return strings.HasPrefix(detected, "image/") || strings.HasPrefix(detected, "audio/") || strings.HasPrefix(detected, "video/") ||
		detected == "application/pdf" || detected == "application/zip" || detected == "application/x-gzip"
}

func modelDiagnosticDeclaredMIME(value string) string {
	if len(value) > 512 {
		return ""
	}
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil || !strings.Contains(mediaType, "/") {
		return ""
	}
	return mediaType
}

func modelDiagnosticDetectMIME(prefix []byte) string {
	if len(prefix) == 0 {
		return ""
	}
	mediaType, _, _ := strings.Cut(http.DetectContentType(prefix), ";")
	return mediaType
}

func modelDiagnosticIsDataURI(value []byte) bool {
	// An empty media type and a list of parameters are both legal. A space
	// in the type token is ordinary prose beginning with "data:" instead.
	if len(value) == 0 {
		return false
	}
	if value[0] == ',' || value[0] == ';' {
		return true
	}
	end := bytes.IndexAny(value, ";, \t\r\n")
	return end > 0 && (value[end] == ';' || value[end] == ',') && bytes.IndexByte(value[:end], '/') >= 0
}

func modelDiagnosticDataURI(value []byte) modelDiagnosticAttachment {
	result := modelDiagnosticAttachment{Kind: "data_uri"}
	declared, content, ok := bytes.Cut(value, []byte(","))
	if !ok {
		return result
	}
	isBase64 := len(declared) >= len(";base64") && bytes.EqualFold(declared[len(declared)-len(";base64"):], []byte(";base64"))
	if isBase64 {
		declared = declared[:len(declared)-len(";base64")]
	}
	if len(declared) <= 512 {
		result.DeclaredMIMEType = modelDiagnosticDeclaredMIME(string(declared))
	}
	if isBase64 {
		if size, detected, ok := modelDiagnosticBase64(content, true); ok {
			result.SizeBytes, result.DetectedMIMEType = &size, detected
		}
		return result
	}
	var prefix [modelDiagnosticSniffSize]byte
	var size int64
	for i := 0; i < len(content); i++ {
		b := content[i]
		if b == '%' {
			if i+2 >= len(content) {
				return result
			}
			decoded, err := strconv.ParseUint(string(content[i+1:i+3]), 16, 8)
			if err != nil {
				return result
			}
			b, i = byte(decoded), i+2
		}
		if size < int64(len(prefix)) {
			prefix[size] = b
		}
		size++
	}
	result.SizeBytes = &size
	result.DetectedMIMEType = modelDiagnosticDetectMIME(prefix[:min(size, int64(len(prefix)))])
	return result
}

// Count encoded characters and check the alphabet without allocating the decoded
// attachment. Only enough base64 to identify its media type is decoded.
func modelDiagnosticBase64(encoded []byte, dataURI bool) (int64, string, bool) {
	const sampleSize = (modelDiagnosticSniffSize + 2) / 3 * 4
	var sample [sampleSize]byte
	var length, padding int
	var standard, urlSafe bool
	for i := 0; i < len(encoded); i++ {
		b := encoded[i]
		if dataURI && b == '%' {
			if i+2 >= len(encoded) {
				return 0, "", false
			}
			decoded, err := strconv.ParseUint(string(encoded[i+1:i+3]), 16, 8)
			if err != nil {
				return 0, "", false
			}
			b, i = byte(decoded), i+2
		}
		switch {
		case b == '\r' || b == '\n':
			continue
		case b == '=':
			padding++
			if padding > 2 {
				return 0, "", false
			}
			continue
		case padding != 0:
			return 0, "", false
		case b == '+' || b == '/':
			standard = true
		case b == '-' || b == '_':
			urlSafe = true
		case b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9':
		default:
			return 0, "", false
		}
		if length < len(sample) {
			sample[length] = b
		}
		length++
	}
	if length == 0 || length%4 == 1 || padding != 0 && (length+padding)%4 != 0 || standard && urlSafe {
		return 0, "", false
	}
	encoding := base64.RawStdEncoding
	if urlSafe {
		encoding = base64.RawURLEncoding
	}
	var decoded [sampleSize / 4 * 3]byte
	n, err := encoding.Decode(decoded[:], sample[:min(length, len(sample))])
	if err != nil {
		return 0, "", false
	}
	return int64(encoding.DecodedLen(length)), modelDiagnosticDetectMIME(decoded[:min(n, modelDiagnosticSniffSize)]), true
}

type modelDiagnosticForm struct {
	Fields map[string][]json.RawMessage           `json:"fields"`
	Files  map[string][]modelDiagnosticAttachment `json:"files"`
}

func modelDiagnosticFormValue(name string, value []byte) json.RawMessage {
	field := modelDiagnosticRole(name, modelDiagnosticField{})
	if !field.redact {
		detected := modelDiagnosticDetectMIME(value[:min(len(value), modelDiagnosticSniffSize)])
		if !utf8.Valid(value) || modelDiagnosticRecognizesMedia(detected) || bytes.IndexByte(value, 0) >= 0 {
			size := int64(len(value))
			return modelDiagnosticMarshal(modelDiagnosticAttachment{Kind: "upload", DetectedMIMEType: detected, SizeBytes: &size})
		}
		// Some multipart APIs carry JSON in text fields. A field is still a
		// string after sanitizing the nested JSON it represents.
		trimmed := bytes.TrimSpace(value)
		if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
			if sanitized, err := modelDiagnosticJSON(value, field); err == nil {
				return modelDiagnosticMarshal(string(sanitized))
			}
		}
	}
	if clean := modelDiagnosticText(value, field); clean != nil {
		return clean
	}
	return modelDiagnosticMarshal(string(value))
}

// modelDiagnosticMultipart uses an already parsed form so the normal model
// handler never needs to materialize or encode a second copy of an upload.
func modelDiagnosticMultipart(form *multipart.Form) ([]byte, error) {
	if form == nil {
		return nil, errModelDiagnosticPayload
	}
	safe := modelDiagnosticForm{
		Fields: make(map[string][]json.RawMessage, len(form.Value)),
		Files:  make(map[string][]modelDiagnosticAttachment, len(form.File)),
	}
	for name, values := range form.Value {
		for _, value := range values {
			safe.Fields[name] = append(safe.Fields[name], modelDiagnosticFormValue(name, []byte(value)))
		}
	}
	for name, files := range form.File {
		for _, header := range files {
			if header == nil {
				return nil, errModelDiagnosticPayload
			}
			size := header.Size
			attachment := modelDiagnosticAttachment{
				Kind:             "upload",
				DeclaredMIMEType: modelDiagnosticDeclaredMIME(header.Header.Get("Content-Type")),
				SizeBytes:        &size,
			}
			if !modelDiagnosticRole(name, modelDiagnosticField{}).redact {
				if file, err := header.Open(); err == nil {
					var prefix [modelDiagnosticSniffSize]byte
					n, _ := io.ReadFull(file, prefix[:])
					attachment.DetectedMIMEType = modelDiagnosticDetectMIME(prefix[:n])
					_ = file.Close()
				}
			}
			safe.Files[name] = append(safe.Files[name], attachment)
		}
	}
	return json.Marshal(safe)
}

func modelDiagnosticMarshal(value any) []byte {
	// All call sites provide a string or a fixed attachment metadata struct.
	raw, _ := json.Marshal(value)
	return raw
}

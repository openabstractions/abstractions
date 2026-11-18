package setup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	download "github.com/openabstractions/abstraction-download/go"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// signedDocumentHost is the one host a signed document is read from.
const signedDocumentHost = "openabstractions.github.io"

// FetchSignedDocument reads a small document whose own signature is its
// check, such as the package feed, through OpenAbstractions' download
// service: the request names no digest, and the bytes are refused above
// limit. Each call is a new download. The caller verifies the signature.
func (t PublicTransfer) FetchSignedDocument(ctx context.Context, address string, limit int64) ([]byte, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Host != signedDocumentHost || u.User != nil || u.RawQuery != "" || u.Fragment != "" || limit <= 0 {
		return nil, errors.New("this document is read only from " + signedDocumentHost + " over HTTPS")
	}
	work, err := t.reserveWork(ctx, "feed-document-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	if err != nil {
		return nil, err
	}
	id := api.RequestIdentity{Key: work.Key, HistoryEpoch: work.HistoryEpoch, Attempt: work.Attempt}
	submission := api.Submission{Identity: id, Kind: download.Kind, RequiredGuarantees: api.AdmissionGuarantees,
		Label: "Read " + u.Path,
		Spec:  request.Encode(&request.Request{Sources: []request.Source{{Scheme: "https", Locator: address}}})}
	jobs, err := t.restore(ctx, work, work.Binding)
	if err != nil {
		return nil, unavailable(err)
	}
	acceptance := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx)
	result, err := acceptance.Submit(submission)
	if err != nil {
		result, err = acceptance.Reconcile(submission.Identity)
	}
	if err != nil {
		return nil, unavailable(fmt.Errorf("the document's download remains uncertain: %w", err))
	}
	if err := acceptanceError(result.Outcome, result.Reason); err != nil {
		return nil, err
	}
	if err := followIntegrationDownload(ctx, t, work); err != nil {
		return nil, err
	}
	var doc bytes.Buffer
	if _, err := t.Copy(ctx, work, limitedWriter{&doc, limit}); err != nil {
		return nil, err
	}
	return doc.Bytes(), nil
}

// limitedWriter refuses bytes past its limit.
type limitedWriter struct {
	dst   *bytes.Buffer
	limit int64
}

func (w limitedWriter) Write(p []byte) (int, error) {
	if int64(w.dst.Len()+len(p)) > w.limit {
		return 0, fmt.Errorf("the document is larger than %d bytes", w.limit)
	}
	return w.dst.Write(p)
}

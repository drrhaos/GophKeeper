package restmode

import (
	"io"
	"net/http"
	"time"
)

// transferTimeout предел ожидания одной операции чтения или записи.
var transferTimeout = time.Minute

// idleTimeout обрывает соединения, которые перестали передавать данные. В отличие от
// ReadTimeout и WriteTimeout не ограничивает общую длительность передачи.
func idleTimeout(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		// Срок мог остаться от предыдущего запроса в том же соединении.
		_ = rc.SetWriteDeadline(time.Time{})
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = &idleBody{ReadCloser: r.Body, rc: rc}
		}
		next.ServeHTTP(&idleWriter{ResponseWriter: w, rc: rc}, r)
		// Остаток ответа сервер отправляет после выхода из обработчика.
		_ = rc.SetWriteDeadline(time.Now().Add(transferTimeout))
	})
}

type idleBody struct {
	io.ReadCloser
	rc *http.ResponseController
}

// Read продлевает срок чтения. После окончания тела срок снимается, иначе сервер
// принял бы его истечение за отключение клиента и отменил бы запрос.
func (b *idleBody) Read(p []byte) (int, error) {
	_ = b.rc.SetReadDeadline(time.Now().Add(transferTimeout))
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		_ = b.rc.SetReadDeadline(time.Time{})
	}
	return n, err
}

type idleWriter struct {
	http.ResponseWriter
	rc *http.ResponseController
}

// Write продлевает срок записи.
func (w *idleWriter) Write(p []byte) (int, error) {
	_ = w.rc.SetWriteDeadline(time.Now().Add(transferTimeout))
	return w.ResponseWriter.Write(p)
}

// Unwrap открывает http.ResponseController исходный ResponseWriter.
func (w *idleWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

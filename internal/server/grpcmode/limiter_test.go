package grpcmode

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestLimiter() (l *loginLimiter, advance func(time.Duration)) {
	now := time.Now()
	return &loginLimiter{now: func() time.Time { return now }}, func(d time.Duration) { now = now.Add(d) }
}

func TestLimiter_Backoff(t *testing.T) {
	l, advance := newTestLimiter()
	for range 5 {
		require.Zero(t, l.acquire("user", "1.1.1.1"))
	}
	wait := l.acquire("user", "1.1.1.1")
	assert.Equal(t, 30*time.Second, wait)
	for range 100 {
		l.acquire("user", "1.1.1.1") // отклоненные попытки не продлевают ожидание
	}
	advance(wait)
	assert.Zero(t, l.acquire("user", "1.1.1.1"))
	assert.NotZero(t, l.acquire("user", "1.1.1.1"))

	l.release("user", "1.1.1.1")
	assert.Zero(t, l.acquire("user", "1.1.1.1"))
	l.trust("user", "1.1.1.1")
	for range 5 {
		assert.Zero(t, l.acquire("user", "1.1.1.1"), "успешный вход не сбросил неудачи")
	}
}

func TestLimiter_Address(t *testing.T) {
	l, _ := newTestLimiter()
	for i := range 30 {
		require.Zero(t, l.acquire(fmt.Sprint(i), "1.1.1.1"))
	}
	assert.NotZero(t, l.acquire("new", "1.1.1.1"))
	assert.NotZero(t, l.acquire("new", "::ffff:1.1.1.1"))
	assert.Zero(t, l.acquire("new", "1.1.1.2"))
}

func TestLimiter_IPv6Network(t *testing.T) {
	l, _ := newTestLimiter()
	for i := range 5 {
		require.Zero(t, l.acquire("user", fmt.Sprintf("2001:db8::%d", i)))
	}
	assert.NotZero(t, l.acquire("user", "2001:db8::ffff"))
	assert.Zero(t, l.acquire("user", "2001:db8:0:1::1"))
}

// Один атакующий сколь угодно долго не закрывает вход с других адресов.
func TestLimiter_SingleAttackerCannotLock(t *testing.T) {
	l, advance := newTestLimiter()
	for range 24 * 60 * 60 {
		l.acquire("victim", "6.6.6.6")
		advance(time.Second)
	}
	assert.Zero(t, l.acquire("victim", "1.1.1.1"))
}

// Распределенная атака ограничена, но не мешает входу с известного адреса.
func TestLimiter_DistributedAttack(t *testing.T) {
	l, advance := newTestLimiter()
	l.trust("victim", "1.1.1.1")
	allowed := 0
	for i := range 1000 {
		if l.acquire("victim", fmt.Sprintf("10.0.%d.%d", i/250, i%250)) == 0 {
			allowed++
		}
	}
	assert.Equal(t, 30, allowed)
	assert.Zero(t, l.acquire("victim", "1.1.1.1"))
	wait := l.acquire("victim", "2.2.2.2")
	assert.Positive(t, wait)
	assert.LessOrEqual(t, wait, 20*time.Second)
	advance(trustedTTL + time.Hour)
	assert.Zero(t, l.acquire("victim", "2.2.2.2"))
}

func TestLimiter_Memory(t *testing.T) {
	l, _ := newTestLimiter()
	for range 4 {
		l.acquire("attacked", "10.0.0.1")
	}
	for i := range maxLimiterKeys + 50 {
		address := fmt.Sprintf("10.%d.%d.%d", 1+i>>16, i>>8&255, i&255)
		l.acquire(fmt.Sprint(i), address)
		if i > maxLimiterKeys-10 {
			l.trust("t"+address, address)
		}
	}
	assert.LessOrEqual(t, len(l.pairs), maxLimiterKeys)
	assert.LessOrEqual(t, len(l.addresses), maxLimiterKeys)
	assert.LessOrEqual(t, len(l.logins), maxLimiterKeys)
	assert.Contains(t, l.logins, "attacked", "вытеснен ключ с наибольшим числом неудач")

	for i := range maxLimiterKeys + 5 {
		l.trusted[pairKey{login: fmt.Sprint(i)}] = time.Time{}
	}
	before := len(l.trusted)
	l.trust("last", "1.1.1.1")
	assert.Equal(t, before, len(l.trusted))
	assert.Contains(t, l.trusted, pairKey{"last", "1.1.1.1"})
}

func TestLimiter_Expiry(t *testing.T) {
	l, advance := newTestLimiter()
	for i := range maxLimiterKeys {
		l.acquire(fmt.Sprint(i), fmt.Sprintf("10.1.%d.%d", i>>8, i&255))
	}
	advance(time.Hour)
	l.acquire("new", "1.1.1.1")
	assert.Len(t, l.logins, 1)
	assert.Len(t, l.addresses, 1)
}

// Параллельные попытки не обходят ограничение.
func TestLimiter_Concurrent(t *testing.T) {
	l, _ := newTestLimiter()
	var allowed atomic.Int64
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			if l.acquire("user", "1.1.1.1") == 0 {
				allowed.Add(1)
			}
		})
	}
	wg.Wait()
	assert.EqualValues(t, 5, allowed.Load())
}

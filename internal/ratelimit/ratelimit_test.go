package ratelimit

import "testing"

func TestBurstThenBlock(t *testing.T) {
	l := New(1, 3)
	for i := 0; i < 3; i++ {
		if !l.Allow("1.1.1.1") {
			t.Fatalf("la petición %d dentro de la ráfaga debía pasar", i)
		}
	}
	if l.Allow("1.1.1.1") {
		t.Fatal("la 4.ª petición inmediata debía bloquearse")
	}
	if !l.Allow("2.2.2.2") {
		t.Fatal("otra IP tiene su propio bucket")
	}
}

func TestDisabled(t *testing.T) {
	var l *Limiter = New(0, 0)
	for i := 0; i < 1000; i++ {
		if !l.Allow("x") {
			t.Fatal("desactivado debe permitir todo")
		}
	}
}

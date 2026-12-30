// spec: UC-ORD-003
package domain

import "testing"

func TestInventoryAvailabilityAndTransitions(t *testing.T) {
	if Available(10, 3) != 7 || Available(3, 5) != 0 {
		t.Fatal("available computation wrong")
	}
	if !CanReserve(10, 3, 7) || CanReserve(10, 3, 8) || CanReserve(10, 0, 0) || CanReserve(10, 0, -1) {
		t.Fatal("reserve predicate wrong")
	}
	// 调整 on_hand 不得低于 reserved 或 0
	if !CanAdjust(10, 3, -7) || CanAdjust(10, 3, -8) || CanAdjust(2, 0, -3) {
		t.Fatal("adjust predicate wrong")
	}
	if !ValidTransition(ReservationReserved, ReservationCommitted) || !ValidTransition(ReservationReserved, ReservationReleased) {
		t.Fatal("valid reservation transitions rejected")
	}
	if ValidTransition(ReservationCommitted, ReservationReleased) || ValidTransition(ReservationReleased, ReservationCommitted) || ValidTransition(ReservationReserved, ReservationReserved) {
		t.Fatal("invalid reservation transition accepted")
	}
}

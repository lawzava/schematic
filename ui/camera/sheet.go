package camera

// AfterSheetClosed is the camera once the phone's block sheet closes. saved
// says the sheet's reveal recorded the camera it found (before) and the one it
// left (after). The camera goes back to before only while it is still after:
// a pan or zoom the person made while the sheet was open stays, and nothing
// reveals the block again (review of #117).
func AfterSheetClosed(saved bool, before, after, now Camera) Camera {
	if saved && now == after {
		return before
	}
	return now
}

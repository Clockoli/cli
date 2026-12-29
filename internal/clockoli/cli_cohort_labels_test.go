package clockoli

// Post-hoc join only by producer and native time. Never included in the
// catalog, input generator, provider prompt or retrieval implementation.
// -1 personal, -2 insufficient information. Task ordinals are repo-local.
var studyLabels = [4][3][15]int{
	{{0, 0, 0, 0, 1, 1, 2, 2, 2, -1, -2, 3, 3, 4, 4}, {5, 5, 5, 1, 1, 4, 4, 4, 2, 2, 2, 3, 3, -1, -2}, {3, 3, 3, 5, 5, 4, 4, 4, 0, 0, 1, 1, 2, -1, -2}},
	{{1, 1, 1, 0, 0, -1, 3, 3, 4, 4, 2, 2, 5, 5, -2}, {0, 0, 1, 1, 2, 2, 2, 4, 4, 4, 3, 3, -1, 5, -2}, {5, 5, 3, 3, 1, 1, 0, 0, 2, 4, 4, 4, 4, -1, -2}},
	{{3, 3, 3, 2, 2, 5, 5, 1, 1, 4, 4, 0, 0, -1, -2}, {0, 0, 0, 1, 1, 2, 2, 2, 3, 3, 4, 4, 5, -1, -2}, {4, 4, 5, 5, 5, 3, 3, 2, 2, 1, 1, 0, 0, -1, -2}},
	{{4, 4, 4, 3, 3, 1, 1, 0, 0, 2, 2, 5, 5, -1, -2}, {0, 0, 0, 1, 1, 2, 2, 5, 5, 3, 4, 4, 4, -1, -2}, {1, 1, 3, 3, 3, 0, 0, 4, 4, 5, 5, 2, 2, -1, -2}},
}

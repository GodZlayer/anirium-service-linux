package main

type inspectorProviderSearch struct {
	ID              string                    `json:"id"`
	Priority        int                       `json:"priority"`
	Started         int                       `json:"started"`
	Completed       int                       `json:"completed"`
	Canceled        int                       `json:"canceled"`
	Results         int                       `json:"results"`
	RawResults      int                       `json:"rawResults"`
	RejectedResults int                       `json:"rejectedResults"`
	SourceSearches  int                       `json:"sourceSearches"`
	ManifestStatus  string                    `json:"manifestStatus,omitempty"`
	Sources         []inspectorProviderSource `json:"sources,omitempty"`
}

type inspectorProviderSource struct {
	ID       string `json:"id"`
	InfoHash string `json:"infoHash,omitempty"`
}

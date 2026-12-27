package lsp

type payload interface{ method() string }

type textDocument struct {
	URI string `json:"uri"`
}

type forDocument[T any] struct {
	TextDocument T `json:"textDocument"`
}

type documentParams = forDocument[textDocument]

type positionParams struct {
	documentParams
	Position Point `json:"position"`
}

type referenceContext struct {
	IncludeDeclaration bool `json:"includeDeclaration"`
}

type referencesParams struct {
	positionParams
	Context referenceContext `json:"context"`
}

type implementationParams struct{ positionParams }

type renameParams struct {
	positionParams
	NewName string `json:"newName"`
}

type diagnosticParams struct{ documentParams }

type watchedFilesParams struct {
	Changes []fileEvent `json:"changes"`
}

type openDocument struct {
	textDocument
	LanguageID string `json:"languageId"`
	Version    int    `json:"version"`
	Text       string `json:"text"`
}

type didOpenParams struct{ forDocument[openDocument] }

type versionedDocument struct {
	textDocument
	Version int `json:"version"`
}

type contentChange struct {
	Text string `json:"text"`
}

type didChangeParams struct {
	forDocument[versionedDocument]
	ContentChanges []contentChange `json:"contentChanges"`
}

type didCloseParams struct{ documentParams }

type cancelParams struct {
	ID int `json:"id"`
}

type workspaceFolder struct {
	URI  string `json:"uri"`
	Name string `json:"name"`
}

type initializationOptions struct {
	PullDiagnostics bool `json:"pullDiagnostics"`
}

type textDocumentCapabilities struct {
	Diagnostic struct{} `json:"diagnostic"`
}

type workspaceEditCapabilities struct {
	DocumentChanges bool `json:"documentChanges"`
}

type workspaceCapabilities struct {
	WorkspaceEdit workspaceEditCapabilities `json:"workspaceEdit"`
}

type capabilities struct {
	forDocument[textDocumentCapabilities]
	Workspace workspaceCapabilities `json:"workspace"`
}

type initializeParams struct {
	ProcessID             int                   `json:"processId"`
	RootURI               string                `json:"rootUri"`
	WorkspaceFolders      []workspaceFolder     `json:"workspaceFolders"`
	InitializationOptions initializationOptions `json:"initializationOptions"`
	Capabilities          capabilities          `json:"capabilities"`
}

type initializedParams struct{}

type shutdownParams struct{}

type exitParams struct{}

func (referencesParams) method() string     { return "textDocument/references" }
func (implementationParams) method() string { return "textDocument/implementation" }
func (renameParams) method() string         { return "textDocument/rename" }
func (diagnosticParams) method() string     { return "textDocument/diagnostic" }
func (watchedFilesParams) method() string   { return "workspace/didChangeWatchedFiles" }
func (cancelParams) method() string         { return "$/cancelRequest" }
func (didOpenParams) method() string        { return "textDocument/didOpen" }
func (didChangeParams) method() string      { return "textDocument/didChange" }
func (didCloseParams) method() string       { return "textDocument/didClose" }
func (initializeParams) method() string     { return "initialize" }
func (initializedParams) method() string    { return "initialized" }
func (shutdownParams) method() string       { return "shutdown" }
func (exitParams) method() string           { return "exit" }

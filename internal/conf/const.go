package conf

const (
	TypeString = "string"
	TypeSelect = "select"
	TypeBool   = "bool"
	TypeText   = "text"
	TypeNumber = "number"
)

const (
	// site
	VERSION      = "version"
	SiteTitle    = "site_title"
	Announcement = "announcement"
	AllowIndexed = "allow_indexed"
	AllowMounted = "allow_mounted"
	RobotsTxt    = "robots_txt"

	Logo      = "logo"
	Favicon   = "favicon"
	MainColor = "main_color"

	// preview
	TextTypes          = "text_types"
	AudioTypes         = "audio_types"
	VideoTypes         = "video_types"
	ImageTypes         = "image_types"
	ProxyTypes         = "proxy_types"
	ProxyIgnoreHeaders = "proxy_ignore_headers"
	AudioAutoplay      = "audio_autoplay"
	VideoAutoplay      = "video_autoplay"

	// global
	HideFiles                     = "hide_files"
	CustomizeHead                 = "customize_head"
	CustomizeBody                 = "customize_body"
	LinkExpiration                = "link_expiration"
	SignAll                       = "sign_all"
	PrivacyRegs                   = "privacy_regs"
	OcrApi                        = "ocr_api"
	FilenameCharMapping           = "filename_char_mapping"
	ForwardDirectLinkParams       = "forward_direct_link_params"
	IgnoreDirectLinkParams        = "ignore_direct_link_params"
	WebauthnLoginEnabled          = "webauthn_login_enabled"
	BaiduDownloadMaxRetry         = "baidu_download_max_retry"
	ProcessMemoryLimitMB          = "process_memory_limit_mb"
	LocalBrowserZipLevel          = "local_browser_zip_level"
	LocalBrowserZipPassword       = "local_browser_zip_password"
	TempFileCleanupRetentionHours = "temp_file_cleanup_retention_hours"

	// index
	SearchIndex     = "search_index"
	AutoUpdateIndex = "auto_update_index"
	IgnorePaths     = "ignore_paths"
	MaxIndexDepth   = "max_index_depth"

	// transmission
	TransmissionUri      = "transmission_uri"
	TransmissionSeedtime = "transmission_seedtime"

	// single
	Token         = "token"
	IndexProgress = "index_progress"

	// SSO
	SSOClientId          = "sso_client_id"
	SSOClientSecret      = "sso_client_secret"
	SSOLoginEnabled      = "sso_login_enabled"
	SSOLoginPlatform     = "sso_login_platform"
	SSOOIDCUsernameKey   = "sso_oidc_username_key"
	SSOOrganizationName  = "sso_organization_name"
	SSOApplicationName   = "sso_application_name"
	SSOEndpointName      = "sso_endpoint_name"
	SSOJwtPublicKey      = "sso_jwt_public_key"
	SSOAutoRegister      = "sso_auto_register"
	SSODefaultDir        = "sso_default_dir"
	SSODefaultPermission = "sso_default_permission"
	SSOCompatibilityMode = "sso_compatibility_mode"

	// ldap
	LdapLoginEnabled      = "ldap_login_enabled"
	LdapServer            = "ldap_server"
	LdapManagerDN         = "ldap_manager_dn"
	LdapManagerPassword   = "ldap_manager_password"
	LdapUserSearchBase    = "ldap_user_search_base"
	LdapUserSearchFilter  = "ldap_user_search_filter"
	LdapDefaultPermission = "ldap_default_permission"
	LdapDefaultDir        = "ldap_default_dir"
	LdapLoginTips         = "ldap_login_tips"

	// s3
	S3Endpoint        = "s3_endpoint"
	S3Region          = "s3_region"
	S3Port            = "s3_port"
	S3AccessKeyID     = "s3_access_key_id"
	S3SecretAccessKey = "s3_secret_access_key"
	S3Buckets         = "s3_buckets"

	MCPEnabled                    = "mcp_enabled"
	MCPDocsRoot                   = "mcp_docs_root"
	MCPTokenHash                  = "mcp_token_hash"
	MCPMaxReadBytes               = "mcp_max_read_bytes"
	MCPDefaultReadBytes           = "mcp_default_read_bytes"
	MCPMaxWriteBytes              = "mcp_max_write_bytes"
	MCPHistoryLimit               = "mcp_history_limit"
	MCPContextBudgetChars         = "mcp_context_budget_chars"
	MCPQueryBudgetChars           = "mcp_query_budget_chars"
	MCPChunkChars                 = "mcp_chunk_chars"
	MCPDefaultSearchLimit         = "mcp_default_search_limit"
	MCPMaintenanceIntervalMinutes = "mcp_maintenance_interval_minutes"

	// qbittorrent
	QbittorrentUrl      = "qbittorrent_url"
	QbittorrentSeedtime = "qbittorrent_seedtime"
)

const (
	UNKNOWN = iota
	FOLDER
	// OFFICE
	VIDEO
	AUDIO
	TEXT
	IMAGE
)

// ContextKey is the type of context keys.
const (
	NoTaskKey    = "no_task"
	CopyGroupKey = "copy_task_group"
)

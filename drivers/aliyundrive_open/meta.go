package aliyundrive_open

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/alist-org/alist/v3/internal/driver"
	"github.com/alist-org/alist/v3/internal/model"
	"github.com/alist-org/alist/v3/internal/op"
)

type Addition struct {
	driver.RootID
	ClientID                string `json:"client_id" help:"Leave client_id and client_secret empty to use the AList official application"`
	ClientSecret            string `json:"client_secret" confidential:"true"`
	RefreshToken            string `json:"refresh_token" required:"true" confidential:"true"`
	AccessToken             string `json:"access_token" confidential:"true"`
	ExpiresAt               int64  `json:"expires_at" type:"number"`
	DriveType               string `json:"drive_type" type:"select" options:"default,resource,backup" default:"default"`
	PartSizeMB              int    `json:"part_size_mb" type:"number" default:"16" help:"Download and upload chunk size in MiB, 1<=n<=64; chunks within each file are sequential"`
	DownloadTaskConcurrency int    `json:"download_task_concurrency" type:"number" default:"3" help:"Maximum simultaneous download files per storage, 1<=n<=16"`
	UploadTaskConcurrency   int    `json:"upload_task_concurrency" type:"number" default:"3" help:"Maximum simultaneous upload files per storage, 1<=n<=16"`
}

type AliyunDriveOpen struct {
	model.Storage
	Addition
	mu        sync.RWMutex
	state     *apiClient
	transport http.RoundTripper
}

type apiClient struct {
	http          *http.Client
	base          string
	cfg           Addition
	mu            sync.Mutex
	life          context.Context
	cancel        context.CancelFunc
	persist       func(Addition) error
	driveID       string
	root          *model.Object
	pending       bool
	refreshErr    error
	downloadSlots chan struct{}
	uploadSlots   chan struct{}
}

func (d *AliyunDriveOpen) Config() driver.Config {
	return driver.Config{Name: "AliyunDriveOpen", DefaultRoot: "root", CheckStatus: true}
}
func (d *AliyunDriveOpen) GetAddition() driver.Additional {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.state == nil {
		return &d.Addition
	}
	a := d.state.snapshot()
	return &a
}

func (d *AliyunDriveOpen) Init(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state != nil {
		if err := d.state.close(); err != nil {
			return err
		}
		d.state = nil
	}
	a := d.Addition
	if err := a.normalizeTransfers(); err != nil {
		return err
	}
	a.ClientID = strings.TrimSpace(a.ClientID)
	a.ClientSecret = strings.TrimSpace(a.ClientSecret)
	a.RefreshToken = strings.TrimSpace(a.RefreshToken)
	if a.RefreshToken == "" || (a.ClientID == "") != (a.ClientSecret == "") {
		return errors.New("AliyunDriveOpen: refresh_token is required; supply both client_id and client_secret or leave both empty for the AList official application")
	}
	if a.RootFolderID == "" {
		a.RootFolderID = "root"
	}
	if a.DriveType == "" {
		a.DriveType = "default"
	}
	if a.DriveType != "default" && a.DriveType != "resource" && a.DriveType != "backup" {
		return errors.New("AliyunDriveOpen: invalid drive_type")
	}
	life, cancel := context.WithCancel(context.Background())
	transport := d.transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	c := &apiClient{base: apiURL, cfg: a, life: life, cancel: cancel, pending: true,
		http: &http.Client{Transport: transport, Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	expected := d.Storage.Addition
	id := d.Storage.ID
	c.persist = func(a Addition) error {
		next, err := op.SaveDriverStorageAddition(id, expected, a)
		if err == nil {
			expected = next
		}
		return err
	}
	// Keep rotated credentials available to GetAddition even if initialization fails.
	d.state = c
	if _, err := c.token(ctx, ""); err != nil {
		return err
	}
	var drives struct {
		Default  string `json:"default_drive_id"`
		Resource string `json:"resource_drive_id"`
		Backup   string `json:"backup_drive_id"`
	}
	if err := c.call(ctx, "/adrive/v1.0/user/getDriveInfo", map[string]string{}, &drives, true); err != nil {
		return err
	}
	switch a.DriveType {
	case "default":
		c.driveID = drives.Default
	case "resource":
		c.driveID = drives.Resource
	case "backup":
		c.driveID = drives.Backup
	}
	if c.driveID == "" {
		return errors.New("AliyunDriveOpen: selected drive is unavailable")
	}
	c.root = &model.Object{ID: a.RootFolderID, Name: "root", IsFolder: true}
	if a.RootFolderID != "root" {
		var f file
		if err := c.call(ctx, fileAPI+"get", map[string]string{"drive_id": c.driveID, "file_id": a.RootFolderID}, &f, true); err != nil {
			return err
		}
		root, err := f.object()
		if err != nil {
			return err
		}
		if !root.IsDir() {
			return errors.New("AliyunDriveOpen: root must be a directory")
		}
		c.root = root
	}
	return nil
}
func (d *AliyunDriveOpen) Drop(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state != nil {
		if err := d.state.close(); err != nil {
			return err
		}
		d.state = nil
	}
	return nil
}

func (c *apiClient) close() error {
	c.cancel()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending {
		return c.save()
	}
	return nil
}

// SaveAddition keeps the core's status save from overwriting credentials owned by this client.
func (d *AliyunDriveOpen) SaveAddition() error {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.state == nil {
		return nil
	}
	d.state.mu.Lock()
	defer d.state.mu.Unlock()
	if d.state.pending {
		return d.state.save()
	}
	return nil
}

func (*AliyunDriveOpen) String() string { return "AliyunDriveOpen" }

func init() { op.RegisterDriver(func() driver.Driver { return &AliyunDriveOpen{} }) }

// The returned completion function must be called once after the database save.
func (d *AliyunDriveOpen) PrepareStorageUpdate(ctx context.Context, raw string) (func(bool), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var incoming Addition
	if err := json.Unmarshal([]byte(raw), &incoming); err != nil {
		return nil, errors.New("AliyunDriveOpen: invalid storage configuration")
	}
	d.mu.Lock()
	if d.state == nil {
		d.mu.Unlock()
		return func(bool) {}, nil
	}
	c := d.state
	c.mu.Lock()
	unlock := func() { c.mu.Unlock(); d.mu.Unlock() }
	current := c.cfg
	if incoming.ClientID != current.ClientID || incoming.ClientSecret != current.ClientSecret || incoming.RefreshToken != current.RefreshToken || incoming.AccessToken != current.AccessToken || incoming.ExpiresAt != current.ExpiresAt {
		unlock()
		return nil, errors.New("AliyunDriveOpen: credentials changed; reload configuration or disable storage before replacing credentials")
	}
	if c.pending {
		if err := c.save(); err != nil {
			unlock()
			return nil, err
		}
	}
	// Keep both locks until the save completes, freezing rotation without stopping
	// requests on a failed database write. Only a committed update discards state.
	return func(committed bool) {
		if committed {
			c.cancel()
			d.state = nil
		}
		unlock()
	}, nil
}

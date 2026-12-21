package ecs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"

	"github.com/overcast-sh/overcast/internal/events"
	"github.com/overcast-sh/overcast/internal/middleware"
	"github.com/overcast-sh/overcast/internal/protocol"
	"github.com/overcast-sh/overcast/internal/serviceutil"
	"github.com/overcast-sh/overcast/internal/state"
)

const (
	nsClusters           = "ecs:clusters"
	nsTaskDefs           = "ecs:task-definitions"
	nsTaskDefFamilies    = "ecs:task-def-families"
	nsTasks              = "ecs:tasks"
	nsTaskContainerLogs  = "ecs:task-container-logs"
	nsServices           = "ecs:services"
	nsTags               = "ecs:tags"
	nsCapacityProviders  = "ecs:capacity-providers"
	nsTaskSets           = "ecs:task-sets"
	nsAccountSettings    = "ecs:account-settings"
	nsContainerInstances = "ecs:container-instances"
	// nsInstance holds this instance's sweep-domain identity, stamped into
	// docker.LabelInstance on every task container. See
	// serviceutil.InstanceDomain.
	nsInstance = "ecs:instance"
)

// Tag is a key-value pair attached to an ECS resource.
type Tag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// Cluster represents a stored ECS cluster.
type Cluster struct {
	ClusterName                       string                         `json:"clusterName"`
	ClusterArn                        string                         `json:"clusterArn"`
	Status                            string                         `json:"status"`
	RegisteredContainerInstancesCount int                            `json:"registeredContainerInstancesCount"`
	RunningTasksCount                 int                            `json:"runningTasksCount"`
	PendingTasksCount                 int                            `json:"pendingTasksCount"`
	ActiveServicesCount               int                            `json:"activeServicesCount"`
	CapacityProviders                 []string                       `json:"capacityProviders,omitempty"`
	DefaultCapacityProviderStrategy   []CapacityProviderStrategyItem `json:"defaultCapacityProviderStrategy,omitempty"`
	// Tags is set only on the copy a Describe call returns for include=TAGS;
	// the stored record never holds them (see withClusterTags).
	Tags []Tag `json:"tags,omitempty"`
}

// CapacityProvider represents an ECS capacity provider resource.
type CapacityProvider struct {
	CapacityProviderArn string `json:"capacityProviderArn"`
	Name                string `json:"name"`
	Status              string `json:"status"`
	UpdateStatus        string `json:"updateStatus,omitempty"`
	Tags                []Tag  `json:"tags,omitempty"`
}

// Scale specifies a percentage-based scale value for a task set.
type Scale struct {
	Unit  string  `json:"unit"`
	Value float64 `json:"value"`
}

// TaskSet represents an ECS task set within a service (CODE_DEPLOY or EXTERNAL controller).
type TaskSet struct {
	Id                   string                `json:"id"`
	TaskSetArn           string                `json:"taskSetArn"`
	ServiceArn           string                `json:"serviceArn"`
	ClusterArn           string                `json:"clusterArn"`
	TaskDefinition       string                `json:"taskDefinition"`
	Status               string                `json:"status"`
	LaunchType           string                `json:"launchType"`
	PlatformVersion      string                `json:"platformVersion,omitempty"`
	PlatformFamily       string                `json:"platformFamily,omitempty"`
	NetworkConfiguration *NetworkConfiguration `json:"networkConfiguration,omitempty"`
	Scale                Scale                 `json:"scale"`
	StabilityStatus      string                `json:"stabilityStatus"`
	StabilityStatusAt    *int64                `json:"stabilityStatusAt,omitempty"`
	CreatedAt            int64                 `json:"createdAt"`
	UpdatedAt            int64                 `json:"updatedAt"`
	ExternalId           string                `json:"externalId,omitempty"`
	Tags                 []Tag                 `json:"tags,omitempty"`
	RunningCount         int                   `json:"runningCount"`
	PendingCount         int                   `json:"pendingCount"`
	ComputedDesiredCount int                   `json:"computedDesiredCount"`
}

// TaskDefinition represents a stored ECS task definition.
type TaskDefinition struct {
	TaskDefinitionArn       string                `json:"taskDefinitionArn"`
	Family                  string                `json:"family"`
	Revision                int                   `json:"revision"`
	Status                  string                `json:"status"`
	NetworkMode             string                `json:"networkMode,omitempty"`
	RequiresCompatibilities []string              `json:"requiresCompatibilities,omitempty"`
	Cpu                     string                `json:"cpu,omitempty"`
	Memory                  string                `json:"memory,omitempty"`
	ContainerDefinitions    []ContainerDefinition `json:"containerDefinitions"`
	Volumes                 []TaskVolume          `json:"volumes,omitempty"`
	// Fields below are stored and echoed rather than acted on: Overcast does
	// not enforce task IAM roles or emulate a CPU architecture. They round-trip
	// because CDK sets them on nearly every task definition and CloudFormation
	// reads them back — dropping them makes DescribeTaskDefinition disagree
	// with what was registered.
	TaskRoleArn      string            `json:"taskRoleArn,omitempty"`
	ExecutionRoleArn string            `json:"executionRoleArn,omitempty"`
	RuntimePlatform  *RuntimePlatform  `json:"runtimePlatform,omitempty"`
	EphemeralStorage *EphemeralStorage `json:"ephemeralStorage,omitempty"`
	PidMode          string            `json:"pidMode,omitempty"`
	IpcMode          string            `json:"ipcMode,omitempty"`
}

// RuntimePlatform is the OS and CPU architecture a task runs on.
type RuntimePlatform struct {
	CpuArchitecture       string `json:"cpuArchitecture,omitempty"`
	OperatingSystemFamily string `json:"operatingSystemFamily,omitempty"`
}

// EphemeralStorage is the scratch space a Fargate task gets.
type EphemeralStorage struct {
	SizeInGiB int `json:"sizeInGiB"`
}

// TaskVolume is a named volume in a task definition. At most one configuration
// may be set; a volume carrying none is AWS's scratch volume, a directory
// created for the task and shared by the containers that mount it.
//
// The zero-configuration case is not an omission: it is what an nginx sidecar
// and an application container use to share a document root, and it is the one
// volume shape Fargate allows besides EFS.
type TaskVolume struct {
	Name                      string                     `json:"name"`
	Host                      *HostVolumeProperties      `json:"host,omitempty"`
	DockerVolumeConfiguration *DockerVolumeConfiguration `json:"dockerVolumeConfiguration,omitempty"`
	EFSVolumeConfiguration    *EFSVolumeConfiguration    `json:"efsVolumeConfiguration,omitempty"`
}

// HostVolumeProperties is AWS's bind-mount volume. SourcePath names a path on
// the container instance — locally, on the Docker daemon's host. Empty, the
// volume is a scratch directory, which is how Fargate task definitions declare
// one (Fargate rejects sourcePath outright).
type HostVolumeProperties struct {
	SourcePath string `json:"sourcePath,omitempty"`
}

// DockerVolumeConfiguration is a Docker-managed volume, supported by AWS only
// under the EC2 launch type.
//
// Scope decides the lifetime: "task" volumes are created with the task and
// removed with it, "shared" volumes outlive it and are never removed by ECS —
// on a real container instance they persist until an operator deletes them, and
// the same holds here, where the developer's Docker daemon *is* the instance.
// Autoprovision applies to shared scope alone: false requires the volume to
// already exist, which is how a pre-created volume is adopted.
type DockerVolumeConfiguration struct {
	Scope         string            `json:"scope,omitempty"`
	Autoprovision bool              `json:"autoprovision,omitempty"`
	Driver        string            `json:"driver,omitempty"`
	DriverOpts    map[string]string `json:"driverOpts,omitempty"`
	Labels        map[string]string `json:"labels,omitempty"`
}

// configCount reports how many volume configurations are set, which AWS caps
// at one.
func (v TaskVolume) configCount() int {
	n := 0
	// A host block with no sourcePath is a scratch volume, not a configuration:
	// CDK emits `host: {}` for a plain shared volume, and rejecting that as a
	// conflict would break every task definition that shares a directory
	// between containers the way AWS documents.
	if v.Host != nil && v.Host.SourcePath != "" {
		n++
	}
	if v.DockerVolumeConfiguration != nil {
		n++
	}
	if v.EFSVolumeConfiguration != nil {
		n++
	}
	return n
}

// EFSVolumeConfiguration mirrors the AWS shape referencing an EFS file system.
type EFSVolumeConfiguration struct {
	FileSystemId        string                  `json:"fileSystemId"`
	RootDirectory       string                  `json:"rootDirectory,omitempty"`
	TransitEncryption   string                  `json:"transitEncryption,omitempty"`
	AuthorizationConfig *EFSAuthorizationConfig `json:"authorizationConfig,omitempty"`
}

// EFSAuthorizationConfig mirrors the AWS access-point/IAM authorization shape.
type EFSAuthorizationConfig struct {
	AccessPointId string `json:"accessPointId,omitempty"`
	IAM           string `json:"iam,omitempty"`
}

// MountPoint mounts a task volume into a container.
type MountPoint struct {
	SourceVolume  string `json:"sourceVolume"`
	ContainerPath string `json:"containerPath"`
	ReadOnly      bool   `json:"readOnly,omitempty"`
}

// ContainerDefinition represents a container within a task definition.
type ContainerDefinition struct {
	Name             string            `json:"name"`
	Image            string            `json:"image"`
	Cpu              int               `json:"cpu,omitempty"`
	Memory           int               `json:"memory,omitempty"`
	Essential        *bool             `json:"essential,omitempty"`
	PortMappings     []PortMapping     `json:"portMappings,omitempty"`
	Environment      []KeyValuePair    `json:"environment,omitempty"`
	EntryPoint       []string          `json:"entryPoint,omitempty"`
	Command          []string          `json:"command,omitempty"`
	WorkingDirectory string            `json:"workingDirectory,omitempty"`
	LogConfiguration *LogConfiguration `json:"logConfiguration,omitempty"`
	MountPoints      []MountPoint      `json:"mountPoints,omitempty"`
	// User and DockerLabels reach the container. The rest round-trip so a
	// definition reads back as it was registered; see TaskDefinition above.
	User         string            `json:"user,omitempty"`
	DockerLabels map[string]string `json:"dockerLabels,omitempty"`
	// Secrets are stored and echoed but NOT yet injected into the container —
	// resolving them needs a Secrets Manager/SSM lookup. A definition carrying
	// them logs a warning at task start rather than silently starting a
	// container missing the variables it was promised.
	Secrets                []ContainerSecret     `json:"secrets,omitempty"`
	HealthCheck            *ContainerHealth      `json:"healthCheck,omitempty"`
	DependsOn              []ContainerDependency `json:"dependsOn,omitempty"`
	ReadonlyRootFilesystem *bool                 `json:"readonlyRootFilesystem,omitempty"`
	Privileged             *bool                 `json:"privileged,omitempty"`
	StopTimeout            int                   `json:"stopTimeout,omitempty"`
	StartTimeout           int                   `json:"startTimeout,omitempty"`
}

// ContainerSecret sources an environment variable from Secrets Manager or SSM.
type ContainerSecret struct {
	Name      string `json:"name"`
	ValueFrom string `json:"valueFrom"`
}

// ContainerHealth is a container's health check definition.
type ContainerHealth struct {
	Command     []string `json:"command,omitempty"`
	Interval    int      `json:"interval,omitempty"`
	Timeout     int      `json:"timeout,omitempty"`
	Retries     int      `json:"retries,omitempty"`
	StartPeriod int      `json:"startPeriod,omitempty"`
}

// ContainerDependency orders container startup within a task.
type ContainerDependency struct {
	ContainerName string `json:"containerName"`
	Condition     string `json:"condition"`
}

// PortMapping maps a container port to a host port.
type PortMapping struct {
	ContainerPort int    `json:"containerPort"`
	HostPort      int    `json:"hostPort,omitempty"`
	Protocol      string `json:"protocol,omitempty"`
}

// KeyValuePair is a name-value pair used for environment variables.
type KeyValuePair struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// LogConfiguration specifies the log driver and options for a container.
type LogConfiguration struct {
	LogDriver string            `json:"logDriver"`
	Options   map[string]string `json:"options,omitempty"`
}

// NetworkConfiguration holds VPC networking settings for awsvpc mode.
type NetworkConfiguration struct {
	AwsvpcConfiguration *AwsvpcConfiguration `json:"awsvpcConfiguration,omitempty"`
}

// AwsvpcConfiguration specifies VPC subnets and security groups for a task.
type AwsvpcConfiguration struct {
	Subnets        []string `json:"subnets,omitempty"`
	SecurityGroups []string `json:"securityGroups,omitempty"`
	AssignPublicIp string   `json:"assignPublicIp,omitempty"`
}

// Attachment represents a network interface (ENI) or other resource attached to a task.
type Attachment struct {
	Id      string         `json:"id"`
	Type    string         `json:"type"`
	Status  string         `json:"status"`
	Details []KeyValuePair `json:"details,omitempty"`
}

// Task represents a running ECS task.
type Task struct {
	TaskArn           string        `json:"taskArn"`
	TaskDefinitionArn string        `json:"taskDefinitionArn"`
	ClusterArn        string        `json:"clusterArn"`
	LastStatus        string        `json:"lastStatus"`
	DesiredStatus     string        `json:"desiredStatus"`
	LaunchType        string        `json:"launchType"`
	Cpu               string        `json:"cpu,omitempty"`
	Memory            string        `json:"memory,omitempty"`
	PlatformVersion   string        `json:"platformVersion,omitempty"`
	PlatformFamily    string        `json:"platformFamily,omitempty"`
	StartedAt         *int64        `json:"startedAt,omitempty"`
	StoppedAt         *int64        `json:"stoppedAt,omitempty"`
	StoppingAt        *int64        `json:"stoppingAt,omitempty"`
	StoppedReason     string        `json:"stoppedReason,omitempty"`
	StopCode          string        `json:"stopCode,omitempty"`
	CreatedAt         int64         `json:"createdAt"`
	Group             string        `json:"group,omitempty"`
	StartedBy         string        `json:"startedBy,omitempty"`
	Containers        []Container   `json:"containers"`
	Overrides         *TaskOverride `json:"overrides,omitempty"`
	Attachments       []Attachment  `json:"attachments,omitempty"`
	// NetworkNamespaceID is the Docker container whose network namespace every
	// container in an awsvpc task shares — Overcast's equivalent of the
	// `~internal~ecs~pause` container the ECS agent runs, and empty for a task
	// in any other network mode. See task_netns.go.
	//
	// Overcast-internal, like Container.DockerID: AWS has no counterpart to
	// report, and the containers a task is made of are the ones the user
	// declared. It is persisted like any other field here — store round-trips
	// go through Task directly — but must never reach a response: see
	// Task.forWire.
	NetworkNamespaceID string `json:"networkNamespaceId,omitempty"`
}

// Container represents a container within a running task.
type Container struct {
	ContainerArn string `json:"containerArn"`
	Name         string `json:"name"`
	Image        string `json:"image"`
	LastStatus   string `json:"lastStatus"`
	ExitCode     *int   `json:"exitCode,omitempty"`
	Reason       string `json:"reason,omitempty"`
	RuntimeId    string `json:"runtimeId,omitempty"`
	// DockerID is the Docker container ID when backed by Docker.
	// Overcast-internal, like Task.NetworkNamespaceID: persisted, but stripped
	// from responses by Task.forWire before a task's containers reach the wire.
	DockerID string `json:"dockerId,omitempty"`
}

// forWire returns a copy of t with the fields that have no AWS Task or
// Container counterpart cleared, for building the value that actually goes
// into an HTTP response — RunTask, StopTask and DescribeTasks all persist and
// work with the full Task, but AWS's Task shape has no networkNamespaceId or
// dockerId member (its awsvpc details live on Attachments instead), so a
// response built from the record directly leaks Overcast's own bookkeeping.
func (t Task) forWire() Task {
	t.NetworkNamespaceID = ""
	if len(t.Containers) > 0 {
		containers := make([]Container, len(t.Containers))
		for i, c := range t.Containers {
			c.DockerID = ""
			containers[i] = c
		}
		t.Containers = containers
	}
	return t
}

// TaskOverride holds overrides applied at RunTask time.
type TaskOverride struct {
	ContainerOverrides []ContainerOverride `json:"containerOverrides,omitempty"`
}

// ContainerOverride holds per-container overrides.
type ContainerOverride struct {
	Name        string         `json:"name,omitempty"`
	Command     []string       `json:"command,omitempty"`
	Environment []KeyValuePair `json:"environment,omitempty"`
}

// ServiceLoadBalancer attaches a service's tasks to an ELB target group.
type ServiceLoadBalancer struct {
	TargetGroupArn   string `json:"targetGroupArn,omitempty"`
	LoadBalancerName string `json:"loadBalancerName,omitempty"`
	ContainerName    string `json:"containerName,omitempty"`
	ContainerPort    int    `json:"containerPort,omitempty"`
}

// DeploymentController specifies the controller type for an ECS service deployment.
type DeploymentController struct {
	Type string `json:"type"`
}

// DeploymentConfiguration holds the rolling-update settings for a service.
type DeploymentConfiguration struct {
	MaximumPercent           *int                      `json:"maximumPercent,omitempty"`
	MinimumHealthyPercent    *int                      `json:"minimumHealthyPercent,omitempty"`
	DeploymentCircuitBreaker *DeploymentCircuitBreaker `json:"deploymentCircuitBreaker,omitempty"`
}

// DeploymentCircuitBreaker decides whether a deployment that cannot reach a
// steady state fails. AWS leaves it off unless a service asks for it, and while
// it is off a stuck deployment stays IN_PROGRESS indefinitely rather than
// transitioning to FAILED — the failure is reported through service events only.
//
// Rollback is stored and echoed but not acted on: a tripped breaker fails the
// deployment and stops placing tasks, where AWS would additionally redeploy the
// last known-good deployment. Documented as a divergence in
// docs/services/ecs.md rather than silently approximated.
type DeploymentCircuitBreaker struct {
	Enable   bool `json:"enable"`
	Rollback bool `json:"rollback"`
}

// CapacityProviderStrategyItem specifies a capacity provider and its weight/base.
type CapacityProviderStrategyItem struct {
	CapacityProvider string `json:"capacityProvider"`
	Weight           int    `json:"weight,omitempty"`
	Base             int    `json:"base,omitempty"`
}

// ecsService represents an ECS service resource.
type ecsService struct {
	ServiceName             string                   `json:"serviceName"`
	ServiceArn              string                   `json:"serviceArn"`
	ClusterArn              string                   `json:"clusterArn"`
	TaskDefinition          string                   `json:"taskDefinition"`
	DesiredCount            int                      `json:"desiredCount"`
	RunningCount            int                      `json:"runningCount"`
	PendingCount            int                      `json:"pendingCount"`
	Status                  string                   `json:"status"`
	LaunchType              string                   `json:"launchType"`
	Events                  []ServiceEvent           `json:"events"`
	CreatedAt               int64                    `json:"createdAt"`
	Deployments             []Deployment             `json:"deployments"`
	SchedulingStrategy      string                   `json:"schedulingStrategy"`
	NetworkConfiguration    *NetworkConfiguration    `json:"networkConfiguration,omitempty"`
	DeploymentController    *DeploymentController    `json:"deploymentController,omitempty"`
	DeploymentConfiguration *DeploymentConfiguration `json:"deploymentConfiguration,omitempty"`
	LoadBalancers           []ServiceLoadBalancer    `json:"loadBalancers,omitempty"`
	// Stored and echoed; Overcast has no health-check grace period, no ECS Exec
	// and no Cloud Map registration to act on them with. They round-trip because
	// CDK sets them and DescribeServices is read back after a deploy.
	HealthCheckGracePeriodSeconds *int                           `json:"healthCheckGracePeriodSeconds,omitempty"`
	EnableExecuteCommand          bool                           `json:"enableExecuteCommand,omitempty"`
	PropagateTags                 string                         `json:"propagateTags,omitempty"`
	ServiceRegistries             []ServiceRegistry              `json:"serviceRegistries,omitempty"`
	PlacementStrategy             []PlacementItem                `json:"placementStrategy,omitempty"`
	PlacementConstraints          []PlacementItem                `json:"placementConstraints,omitempty"`
	CapacityProviderStrategy      []CapacityProviderStrategyItem `json:"capacityProviderStrategy,omitempty"`
	PlatformVersion               string                         `json:"platformVersion,omitempty"`
	PlatformFamily                string                         `json:"platformFamily,omitempty"`
	// TaskSets holds the ARNs of this service's task sets — Overcast's own
	// index, appended to and filtered by CreateTaskSet/DeleteTaskSet. AWS's
	// Service.taskSets member is a list of full TaskSet objects, not ARNs, so
	// this is persisted but never put on the wire directly: see forWire.
	TaskSets []string `json:"taskSets,omitempty"`
	// Tags is set only on the copy DescribeServices returns for include=TAGS;
	// the stored record never holds them (see withServiceTags).
	Tags []Tag `json:"tags,omitempty"`
}

// forWire returns a copy of svc with the fields that have no direct AWS
// Service wire representation cleared. TaskSets is Overcast's internal ARN
// index; AWS's own taskSets member is a list of full TaskSet objects, which
// Overcast does not fabricate, so the member is omitted rather than
// misrepresented.
func (svc ecsService) forWire() ecsService {
	svc.TaskSets = nil
	return svc
}

// ServiceRegistry links a service to a service-discovery registry (Cloud Map).
type ServiceRegistry struct {
	RegistryArn   string `json:"registryArn,omitempty"`
	Port          int    `json:"port,omitempty"`
	ContainerName string `json:"containerName,omitempty"`
	ContainerPort int    `json:"containerPort,omitempty"`
}

// PlacementItem is a placement strategy or constraint. Overcast places every
// task the same way, so these are recorded rather than applied.
type PlacementItem struct {
	Type       string `json:"type,omitempty"`
	Field      string `json:"field,omitempty"`
	Expression string `json:"expression,omitempty"`
}

// ServiceEvent represents a timestamped event in a service's history.
type ServiceEvent struct {
	ID        string  `json:"id"`
	CreatedAt float64 `json:"createdAt"`
	Message   string  `json:"message"`
}

// Deployment represents a deployment within an ECS service.
type Deployment struct {
	ID                   string                `json:"id"`
	Status               string                `json:"status"`
	TaskDefinition       string                `json:"taskDefinition"`
	DesiredCount         int                   `json:"desiredCount"`
	RunningCount         int                   `json:"runningCount"`
	PendingCount         int                   `json:"pendingCount"`
	FailedTasks          int                   `json:"failedTasks"`
	CreatedAt            int64                 `json:"createdAt"`
	UpdatedAt            int64                 `json:"updatedAt"`
	NetworkConfiguration *NetworkConfiguration `json:"networkConfiguration,omitempty"`
	PlatformVersion      string                `json:"platformVersion,omitempty"`
	PlatformFamily       string                `json:"platformFamily,omitempty"`
	// RolloutState is reported only for the ECS (rolling update) deployment
	// controller, matching AWS, which omits it for CODE_DEPLOY and EXTERNAL.
	RolloutState       string `json:"rolloutState,omitempty"`
	RolloutStateReason string `json:"rolloutStateReason,omitempty"`
}

// ecsStore wraps state.Store with ECS-specific helpers.
type ecsStore struct {
	mu            sync.Mutex
	store         state.Store
	defaultRegion string

	// eventBridge is the EventBridge bus publisher wired by
	// Service.InitEventBridge. nil in most tests, and delivery is skipped
	// then rather than attempted against nothing — see notifyTaskStateChange
	// in eventbridge.go.
	eventBridge events.BusPublisher
}

func newECSStore(store state.Store, defaultRegion string) *ecsStore {
	return &ecsStore{store: store, defaultRegion: defaultRegion}
}

// region extracts the per-request region from context, falling back to the default.
func (s *ecsStore) region(ctx context.Context) string {
	return middleware.RegionFromContext(ctx, s.defaultRegion)
}

// ---- Cluster operations -------------------------------------------------------

func (s *ecsStore) putCluster(ctx context.Context, c *Cluster) *protocol.AWSError {
	raw, err := json.Marshal(c)
	if err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	if err := s.store.Set(ctx, nsClusters, serviceutil.RegionKey(s.region(ctx), c.ClusterName), string(raw)); err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	return nil
}

func (s *ecsStore) getCluster(ctx context.Context, name string) (*Cluster, *protocol.AWSError) {
	raw, found, err := s.store.Get(ctx, nsClusters, serviceutil.RegionKey(s.region(ctx), name))
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	if !found {
		return nil, &protocol.AWSError{
			Code:       "ClusterNotFoundException",
			Message:    fmt.Sprintf("Cluster not found: %s", name),
			HTTPStatus: http.StatusBadRequest,
		}
	}
	var c Cluster
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	return &c, nil
}

func (s *ecsStore) listClusters(ctx context.Context) ([]Cluster, *protocol.AWSError) {
	pairs, err := s.store.Scan(ctx, nsClusters, serviceutil.RegionKey(s.region(ctx), ""))
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	clusters := make([]Cluster, 0, len(pairs))
	for _, p := range pairs {
		var c Cluster
		if err := json.Unmarshal([]byte(p.Value), &c); err != nil {
			continue
		}
		clusters = append(clusters, c)
	}
	return clusters, nil
}

func (s *ecsStore) deleteCluster(ctx context.Context, name string) *protocol.AWSError {
	if err := s.store.Delete(ctx, nsClusters, serviceutil.RegionKey(s.region(ctx), name)); err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	return nil
}

// ---- Task definition operations -----------------------------------------------

func (s *ecsStore) putTaskDefinition(ctx context.Context, td *TaskDefinition) *protocol.AWSError {
	raw, err := json.Marshal(td)
	if err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	key := fmt.Sprintf("%s:%d", td.Family, td.Revision)
	if err := s.store.Set(ctx, nsTaskDefs, serviceutil.RegionKey(s.region(ctx), key), string(raw)); err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	return nil
}

func (s *ecsStore) getTaskDefinition(ctx context.Context, family string, revision int) (*TaskDefinition, *protocol.AWSError) {
	key := fmt.Sprintf("%s:%d", family, revision)
	raw, found, err := s.store.Get(ctx, nsTaskDefs, serviceutil.RegionKey(s.region(ctx), key))
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	if !found {
		return nil, &protocol.AWSError{
			Code:       "ClientException",
			Message:    fmt.Sprintf("Unable to describe task definition: %s:%d", family, revision),
			HTTPStatus: http.StatusBadRequest,
		}
	}
	var td TaskDefinition
	if err := json.Unmarshal([]byte(raw), &td); err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	return &td, nil
}

func (s *ecsStore) getLatestTaskDefinition(ctx context.Context, family string) (*TaskDefinition, *protocol.AWSError) {
	rev, aerr := s.currentRevision(ctx, family)
	if aerr != nil {
		return nil, aerr
	}
	if rev == 0 {
		return nil, &protocol.AWSError{
			Code:       "ClientException",
			Message:    fmt.Sprintf("Unable to describe task definition: %s", family),
			HTTPStatus: http.StatusBadRequest,
		}
	}
	return s.getTaskDefinition(ctx, family, rev)
}

func (s *ecsStore) listTaskDefinitions(ctx context.Context) ([]TaskDefinition, *protocol.AWSError) {
	pairs, err := s.store.Scan(ctx, nsTaskDefs, serviceutil.RegionKey(s.region(ctx), ""))
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	defs := make([]TaskDefinition, 0, len(pairs))
	for _, p := range pairs {
		var td TaskDefinition
		if err := json.Unmarshal([]byte(p.Value), &td); err != nil {
			continue
		}
		defs = append(defs, td)
	}
	return defs, nil
}

func (s *ecsStore) listTaskDefinitionsByFamily(ctx context.Context, family string) ([]TaskDefinition, *protocol.AWSError) {
	prefix := serviceutil.RegionKey(s.region(ctx), family+":")
	pairs, err := s.store.Scan(ctx, nsTaskDefs, prefix)
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	defs := make([]TaskDefinition, 0, len(pairs))
	for _, p := range pairs {
		var td TaskDefinition
		if err := json.Unmarshal([]byte(p.Value), &td); err != nil {
			continue
		}
		defs = append(defs, td)
	}
	return defs, nil
}

// ---- Revision counter ---------------------------------------------------------

// nextRevision increments and returns the next revision number for family.
func (s *ecsStore) nextRevision(ctx context.Context, family string) (int, *protocol.AWSError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := serviceutil.RegionKey(s.region(ctx), family)
	raw, found, err := s.store.Get(ctx, nsTaskDefFamilies, key)
	if err != nil {
		return 0, protocol.Wrap(protocol.ErrInternalError, err)
	}
	rev := 0
	if found {
		rev, _ = strconv.Atoi(raw)
	}
	rev++
	if err := s.store.Set(ctx, nsTaskDefFamilies, key, strconv.Itoa(rev)); err != nil {
		return 0, protocol.Wrap(protocol.ErrInternalError, err)
	}
	return rev, nil
}

// currentRevision returns the current (latest) revision for family without incrementing.
func (s *ecsStore) currentRevision(ctx context.Context, family string) (int, *protocol.AWSError) {
	key := serviceutil.RegionKey(s.region(ctx), family)
	raw, found, err := s.store.Get(ctx, nsTaskDefFamilies, key)
	if err != nil {
		return 0, protocol.Wrap(protocol.ErrInternalError, err)
	}
	if !found {
		return 0, nil
	}
	rev, _ := strconv.Atoi(raw)
	return rev, nil
}

// ---- Task operations ----------------------------------------------------------

func (s *ecsStore) putTask(ctx context.Context, task *Task) *protocol.AWSError {
	clusterName := extractClusterName(task.ClusterArn)
	taskID := extractTaskID(task.TaskArn)

	// Read the prior record before overwriting it so the write below can tell
	// whether the task's lastStatus actually changed — see
	// notifyTaskStateChange in eventbridge.go. A lookup failure (including
	// "not found", the very first write for this task) just means prev is
	// nil; it is not fatal to the put itself.
	prev, _ := s.getTask(ctx, clusterName, taskID)

	raw, err := json.Marshal(task)
	if err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	key := serviceutil.RegionKey(s.region(ctx), clusterName+"/"+taskID)
	if err := s.store.Set(ctx, nsTasks, key, string(raw)); err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	s.notifyTaskStateChange(ctx, prev, task)
	return nil
}

func (s *ecsStore) getTask(ctx context.Context, cluster, taskID string) (*Task, *protocol.AWSError) {
	key := serviceutil.RegionKey(s.region(ctx), cluster+"/"+taskID)
	raw, found, err := s.store.Get(ctx, nsTasks, key)
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	if !found {
		return nil, nil
	}
	var t Task
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	return &t, nil
}

func (s *ecsStore) deleteTask(ctx context.Context, cluster, taskID string) *protocol.AWSError {
	key := serviceutil.RegionKey(s.region(ctx), cluster+"/"+taskID)
	if err := s.store.Delete(ctx, nsTasks, key); err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	return nil
}

func (s *ecsStore) listTasks(ctx context.Context, cluster string) ([]Task, *protocol.AWSError) {
	prefix := serviceutil.RegionKey(s.region(ctx), cluster+"/")
	pairs, err := s.store.Scan(ctx, nsTasks, prefix)
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	tasks := make([]Task, 0, len(pairs))
	for _, p := range pairs {
		var t Task
		if err := json.Unmarshal([]byte(p.Value), &t); err != nil {
			continue
		}
		tasks = append(tasks, t)
	}
	return tasks, nil
}

// listAllTasks returns all tasks across all clusters in the current region.
func (s *ecsStore) listAllTasks(ctx context.Context) ([]Task, *protocol.AWSError) {
	prefix := serviceutil.RegionKey(s.region(ctx), "")
	pairs, err := s.store.Scan(ctx, nsTasks, prefix)
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	tasks := make([]Task, 0, len(pairs))
	for _, p := range pairs {
		var t Task
		if err := json.Unmarshal([]byte(p.Value), &t); err != nil {
			continue
		}
		tasks = append(tasks, t)
	}
	return tasks, nil
}

// taskContainerLogs is the bounded final log tail captured when a container
// exits, with the time it was taken. The capture time is the difference between
// "here is what the container said" and "here is what the container said, four
// hours ago, before the deployment you are looking at" — RDS carries one on its
// retained copy for the same reason.
type taskContainerLogs struct {
	Logs string `json:"logs"`
	// CapturedAt is RFC3339 UTC, formatted at capture. A string rather than a
	// time.Time so the record round-trips through the state store byte for byte.
	CapturedAt string `json:"capturedAt,omitempty"`
}

// putTaskContainerLogs retains the bounded final log tail captured when a
// container exits. It lives in its own namespace rather than on Task so the
// emulator-only diagnostic data can never leak into DescribeTasks' AWS response
// shape — and so it can be dropped with the task record; see
// deleteTaskContainerLogs.
func (s *ecsStore) putTaskContainerLogs(ctx context.Context, cluster, taskID, container string, rec taskContainerLogs) *protocol.AWSError {
	raw, err := json.Marshal(rec)
	if err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	key := taskContainerLogsKey(s.region(ctx), cluster, taskID, container)
	if err := s.store.Set(ctx, nsTaskContainerLogs, key, string(raw)); err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	return nil
}

// getTaskContainerLogs reads back a retained tail.
//
// A stored value that does not decode as a record is one written before the
// record had a shape — the namespace held the bare log text — and is returned
// as the logs it is. The emptiness test is the other half of that: a container
// whose own output happens to be a JSON object decodes into a record with
// nothing in it, and would otherwise come back as no logs at all.
func (s *ecsStore) getTaskContainerLogs(ctx context.Context, cluster, taskID, container string) (taskContainerLogs, bool, *protocol.AWSError) {
	key := taskContainerLogsKey(s.region(ctx), cluster, taskID, container)
	raw, found, err := s.store.Get(ctx, nsTaskContainerLogs, key)
	if err != nil {
		return taskContainerLogs{}, false, protocol.Wrap(protocol.ErrInternalError, err)
	}
	if !found {
		return taskContainerLogs{}, false, nil
	}
	var rec taskContainerLogs
	if err := json.Unmarshal([]byte(raw), &rec); err != nil || (rec.Logs == "" && rec.CapturedAt == "") {
		return taskContainerLogs{Logs: raw}, true, nil
	}
	return rec, true, nil
}

// deleteTaskContainerLogs drops every container's retained tail for one task.
// Called where the task record itself is reaped, which is what bounds the
// namespace — see reapTaskCompanions for why nothing else can.
func (s *ecsStore) deleteTaskContainerLogs(ctx context.Context, task *Task) *protocol.AWSError {
	region := s.region(ctx)
	cluster, taskID := extractClusterName(task.ClusterArn), extractTaskID(task.TaskArn)
	for _, c := range task.Containers {
		if err := s.store.Delete(ctx, nsTaskContainerLogs, taskContainerLogsKey(region, cluster, taskID, c.Name)); err != nil {
			return protocol.Wrap(protocol.ErrInternalError, err)
		}
	}
	return nil
}

func taskContainerLogsKey(region, cluster, taskID, container string) string {
	return serviceutil.RegionKey(region, cluster+"/"+taskID+"/"+container)
}

// ---- Service operations -------------------------------------------------------

func (s *ecsStore) putService(ctx context.Context, clusterName string, svc *ecsService) *protocol.AWSError {
	raw, err := json.Marshal(svc)
	if err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	key := serviceutil.RegionKey(s.region(ctx), clusterName+"/"+svc.ServiceName)
	if err := s.store.Set(ctx, nsServices, key, string(raw)); err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	return nil
}

func (s *ecsStore) getService(ctx context.Context, clusterName, serviceName string) (*ecsService, *protocol.AWSError) {
	key := serviceutil.RegionKey(s.region(ctx), clusterName+"/"+serviceName)
	raw, found, err := s.store.Get(ctx, nsServices, key)
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	if !found {
		return nil, &protocol.AWSError{
			Code:       "ServiceNotFoundException",
			Message:    "Service not found.",
			HTTPStatus: http.StatusBadRequest,
		}
	}
	var svc ecsService
	if err := json.Unmarshal([]byte(raw), &svc); err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	return &svc, nil
}

func (s *ecsStore) listServices(ctx context.Context, clusterName string) ([]ecsService, *protocol.AWSError) {
	prefix := serviceutil.RegionKey(s.region(ctx), clusterName+"/")
	pairs, err := s.store.Scan(ctx, nsServices, prefix)
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	services := make([]ecsService, 0, len(pairs))
	for _, p := range pairs {
		var svc ecsService
		if err := json.Unmarshal([]byte(p.Value), &svc); err != nil {
			continue
		}
		services = append(services, svc)
	}
	return services, nil
}

// ---- Task definition family listing -------------------------------------------

// listTaskDefinitionFamilies returns the distinct family names that have registered task definitions.
//
// storage-plan.md item 3.1 evaluation: nsTaskDefFamilies stores a plain
// revision counter per family (see nextRevision/currentRevision above), not a
// JSON blob, and this function only needs the key (the family name) — it
// never reads or unmarshals the value. List is therefore already a single
// store round trip with nothing to decode, so there is no List+Get N+1 to
// fix and no malformed-record isolation gap here (a corrupt counter value
// would still leave the family visible, since only the key is inspected).
// Converting this to Scan would add a wasted per-key value fetch with no
// corresponding benefit, so it deliberately stays List-based — see the
// storage-plan.md Wave 3 notes for the corresponding "no bug" write-up.
func (s *ecsStore) listTaskDefinitionFamilies(ctx context.Context) ([]string, *protocol.AWSError) {
	keys, err := s.store.List(ctx, nsTaskDefFamilies, serviceutil.RegionKey(s.region(ctx), ""))
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	prefix := serviceutil.RegionKey(s.region(ctx), "")
	families := make([]string, 0, len(keys))
	for _, k := range keys {
		if len(k) > len(prefix) {
			families = append(families, k[len(prefix):])
		}
	}
	return families, nil
}

// ---- Capacity provider operations --------------------------------------------

func (s *ecsStore) putCapacityProvider(ctx context.Context, cp *CapacityProvider) *protocol.AWSError {
	raw, err := json.Marshal(cp)
	if err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	if err := s.store.Set(ctx, nsCapacityProviders, serviceutil.RegionKey(s.region(ctx), cp.Name), string(raw)); err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	return nil
}

func (s *ecsStore) getCapacityProvider(ctx context.Context, name string) (*CapacityProvider, *protocol.AWSError) {
	raw, found, err := s.store.Get(ctx, nsCapacityProviders, serviceutil.RegionKey(s.region(ctx), name))
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	if !found {
		return nil, nil
	}
	var cp CapacityProvider
	if err := json.Unmarshal([]byte(raw), &cp); err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	return &cp, nil
}

func (s *ecsStore) listCapacityProviders(ctx context.Context) ([]CapacityProvider, *protocol.AWSError) {
	pairs, err := s.store.Scan(ctx, nsCapacityProviders, serviceutil.RegionKey(s.region(ctx), ""))
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	cps := make([]CapacityProvider, 0, len(pairs))
	for _, p := range pairs {
		var cp CapacityProvider
		if err := json.Unmarshal([]byte(p.Value), &cp); err != nil {
			continue
		}
		cps = append(cps, cp)
	}
	return cps, nil
}

// ---- Task set operations -----------------------------------------------------

func (s *ecsStore) putTaskSet(ctx context.Context, clusterName, serviceName string, ts *TaskSet) *protocol.AWSError {
	raw, err := json.Marshal(ts)
	if err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	key := serviceutil.RegionKey(s.region(ctx), clusterName+"/"+serviceName+"/"+ts.Id)
	if err := s.store.Set(ctx, nsTaskSets, key, string(raw)); err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	return nil
}

func (s *ecsStore) getTaskSet(ctx context.Context, clusterName, serviceName, taskSetID string) (*TaskSet, *protocol.AWSError) {
	key := serviceutil.RegionKey(s.region(ctx), clusterName+"/"+serviceName+"/"+taskSetID)
	raw, found, err := s.store.Get(ctx, nsTaskSets, key)
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	if !found {
		return nil, nil
	}
	var ts TaskSet
	if err := json.Unmarshal([]byte(raw), &ts); err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	return &ts, nil
}

func (s *ecsStore) listTaskSets(ctx context.Context, clusterName, serviceName string) ([]TaskSet, *protocol.AWSError) {
	prefix := serviceutil.RegionKey(s.region(ctx), clusterName+"/"+serviceName+"/")
	pairs, err := s.store.Scan(ctx, nsTaskSets, prefix)
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	sets := make([]TaskSet, 0, len(pairs))
	for _, p := range pairs {
		var ts TaskSet
		if err := json.Unmarshal([]byte(p.Value), &ts); err != nil {
			continue
		}
		sets = append(sets, ts)
	}
	return sets, nil
}

func (s *ecsStore) deleteTaskSet(ctx context.Context, clusterName, serviceName, taskSetID string) *protocol.AWSError {
	key := serviceutil.RegionKey(s.region(ctx), clusterName+"/"+serviceName+"/"+taskSetID)
	if err := s.store.Delete(ctx, nsTaskSets, key); err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	return nil
}

// ---- Account setting operations ----------------------------------------------

// AccountSetting holds a user-level ECS account setting override.
type AccountSetting struct {
	Name         string `json:"name"`
	Value        string `json:"value"`
	PrincipalArn string `json:"principalArn"`
}

func (s *ecsStore) putAccountSetting(ctx context.Context, setting *AccountSetting) *protocol.AWSError {
	raw, err := json.Marshal(setting)
	if err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	key := serviceutil.RegionKey(s.region(ctx), setting.Name)
	if err := s.store.Set(ctx, nsAccountSettings, key, string(raw)); err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	return nil
}

func (s *ecsStore) getAccountSetting(ctx context.Context, name string) (*AccountSetting, *protocol.AWSError) {
	raw, found, err := s.store.Get(ctx, nsAccountSettings, serviceutil.RegionKey(s.region(ctx), name))
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	if !found {
		return nil, nil
	}
	var setting AccountSetting
	if err := json.Unmarshal([]byte(raw), &setting); err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	return &setting, nil
}

func (s *ecsStore) deleteAccountSetting(ctx context.Context, name string) *protocol.AWSError {
	if err := s.store.Delete(ctx, nsAccountSettings, serviceutil.RegionKey(s.region(ctx), name)); err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	return nil
}

// ---- Container instance operations ------------------------------------------

// ContainerInstance represents a registered ECS container instance. AWS's
// ContainerInstance shape has no clusterName member — Overcast only ever
// needed it to scope the store key, which putContainerInstance now takes as
// an explicit parameter instead of carrying it on the wire type.
type ContainerInstance struct {
	ContainerInstanceArn string `json:"containerInstanceArn"`
	Ec2InstanceId        string `json:"ec2InstanceId,omitempty"`
	Status               string `json:"status"`
	AgentConnected       bool   `json:"agentConnected"`
	RunningTasksCount    int    `json:"runningTasksCount"`
	PendingTasksCount    int    `json:"pendingTasksCount"`
	RegisteredAt         int64  `json:"registeredAt"`
}

func (s *ecsStore) putContainerInstance(ctx context.Context, clusterName string, ci *ContainerInstance) *protocol.AWSError {
	raw, err := json.Marshal(ci)
	if err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	key := serviceutil.RegionKey(s.region(ctx), clusterName+"/"+ci.ContainerInstanceArn)
	if err := s.store.Set(ctx, nsContainerInstances, key, string(raw)); err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	return nil
}

func (s *ecsStore) getContainerInstance(ctx context.Context, clusterName, arnOrID string) (*ContainerInstance, *protocol.AWSError) {
	key := serviceutil.RegionKey(s.region(ctx), clusterName+"/"+arnOrID)
	raw, found, err := s.store.Get(ctx, nsContainerInstances, key)
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	if !found {
		return nil, nil
	}
	var ci ContainerInstance
	if err := json.Unmarshal([]byte(raw), &ci); err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	return &ci, nil
}

func (s *ecsStore) listContainerInstances(ctx context.Context, clusterName string) ([]ContainerInstance, *protocol.AWSError) {
	prefix := serviceutil.RegionKey(s.region(ctx), clusterName+"/")
	pairs, err := s.store.Scan(ctx, nsContainerInstances, prefix)
	if err != nil {
		return nil, protocol.Wrap(protocol.ErrInternalError, err)
	}
	instances := make([]ContainerInstance, 0, len(pairs))
	for _, p := range pairs {
		var ci ContainerInstance
		if err := json.Unmarshal([]byte(p.Value), &ci); err != nil {
			continue
		}
		instances = append(instances, ci)
	}
	return instances, nil
}

func (s *ecsStore) deleteContainerInstance(ctx context.Context, clusterName, arn string) *protocol.AWSError {
	key := serviceutil.RegionKey(s.region(ctx), clusterName+"/"+arn)
	if err := s.store.Delete(ctx, nsContainerInstances, key); err != nil {
		return protocol.Wrap(protocol.ErrInternalError, err)
	}
	return nil
}

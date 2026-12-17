package ops

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	rancherapi "github.com/futuretea/rancher-mcp-server/pkg/client/rancher"
)

type clusterConfigResolver struct {
	service             *ConfigLookupService
	ctx                 context.Context
	cluster             rancherapi.Cluster
	key                 string
	includeSecretValues bool

	objects       map[string]*configObject
	loaded        map[string]bool
	issueSeen     map[string]struct{}
	issues        []Issue
	configMapsSet map[string]struct{}
	secretsSet    map[string]struct{}

	fallbackLoaded map[string]bool
	fallbackItems  map[string][]unstructured.Unstructured

	servicesLoaded bool
	services       []unstructured.Unstructured
}

func (r *clusterConfigResolver) matchByService(
	candidates []configWorkloadCandidate,
	workloadName string,
	namespaces []string,
	exact bool,
) []matchedConfigWorkload {
	services := r.loadServices(namespaces)
	if len(services) == 0 {
		return nil
	}
	needle := strings.ToLower(workloadName)
	selectedServices := make([]unstructured.Unstructured, 0)
	for _, service := range services {
		lowerName := strings.ToLower(service.GetName())
		if exact && lowerName == needle {
			selectedServices = append(selectedServices, service)
		} else if !exact && strings.Contains(lowerName, needle) && lowerName != needle {
			selectedServices = append(selectedServices, service)
		}
	}
	if len(selectedServices) == 0 {
		return nil
	}
	nameMatch := configMatchServicePartial
	if exact {
		nameMatch = configMatchServiceExact
	}
	return selectWorkloadsByServices(selectedServices, candidates, nameMatch)
}

func (r *clusterConfigResolver) loadServices(namespaces []string) []unstructured.Unstructured {
	if r.servicesLoaded {
		return r.services
	}
	r.servicesLoaded = true
	services := make([]unstructured.Unstructured, 0)
	seenServices := make(map[string]struct{})
	for _, namespace := range namespaces {
		list, err := r.service.reader.ListResources(r.ctx, r.cluster.ID, "service", namespace, nil)
		if err != nil {
			r.addIssue(issueFromError(r.cluster, err))
			continue
		}
		for _, service := range list.Items {
			key := service.GetNamespace() + "\x00" + service.GetName()
			if _, seen := seenServices[key]; seen {
				continue
			}
			seenServices[key] = struct{}{}
			services = append(services, service)
		}
	}
	r.services = services
	return services
}

func selectWorkloadsByServices(
	services []unstructured.Unstructured,
	candidates []configWorkloadCandidate,
	nameMatch string,
) []matchedConfigWorkload {
	matched := make([]matchedConfigWorkload, 0)
	seen := make(map[string]struct{})
	for _, service := range services {
		selector, _, _ := unstructured.NestedStringMap(service.Object, "spec", "selector")
		if len(selector) == 0 {
			continue
		}
		for _, candidate := range candidates {
			if !labelsContain(candidate.labels, selector) {
				continue
			}
			key := candidate.namespace + "\x00" + candidate.kind + "\x00" + candidate.name
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			matched = append(matched, matchedConfigWorkload{
				candidate:      candidate,
				nameMatch:      nameMatch,
				matchedService: service.GetName(),
			})
		}
	}
	return matched
}

func (r *clusterConfigResolver) resolveWorkload(matched matchedConfigWorkload) []ConfigSource {
	namespace := matched.candidate.namespace
	sources := make([]ConfigSource, 0)
	seen := make(map[string]struct{})
	podSpec, found, _ := unstructured.NestedMap(
		matched.candidate.object.Object, "spec", "template", "spec",
	)
	if found {
		mountPaths := configVolumeMountPaths(podSpec)
		for _, container := range configContainers(podSpec) {
			containerName, _ := container["name"].(string)
			r.resolveContainerEnv(namespace, containerName, container, &sources, seen)
			r.resolveContainerEnvFrom(namespace, containerName, container, &sources, seen)
		}
		r.resolveVolumes(namespace, podSpec, mountPaths, &sources, seen)
	}
	if len(sources) == 0 {
		r.resolveNameConventionFallback(namespace, matched.candidate.name, &sources, seen)
	}
	sortConfigSources(sources)
	return sources
}

func (r *clusterConfigResolver) resolveContainerEnv(
	namespace, containerName string,
	container map[string]any,
	sources *[]ConfigSource,
	seen map[string]struct{},
) {
	envs, _ := container["env"].([]any)
	for _, raw := range envs {
		env, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		envName, _ := env["name"].(string)
		if value, ok := env["value"].(string); ok && value != "" {
			if envNamesMatch(envName, r.key) {
				r.addSource(sources, seen, ConfigSource{
					SourceType: configSourceEnv,
					Name:       envName,
					Key:        envName,
					Container:  containerName,
					Value:      value,
					Referenced: true,
					MatchedBy:  configMatchedByEnvName,
				})
				continue
			}
			if extracted, ok := extractConfigValueFromContent(value, r.key); ok {
				r.addSource(sources, seen, ConfigSource{
					SourceType: configSourceEnv,
					Name:       envName,
					Key:        envName,
					Container:  containerName,
					Value:      extracted,
					Referenced: true,
					MatchedBy:  configMatchedByContentPath,
				})
			}
			continue
		}
		valueFrom, ok := env["valueFrom"].(map[string]any)
		if !ok {
			continue
		}
		if ref, ok := valueFrom["configMapKeyRef"].(map[string]any); ok {
			r.resolveKeyRef(configSourceConfigMap, namespace, ref, containerName, envName, sources, seen)
		}
		if ref, ok := valueFrom["secretKeyRef"].(map[string]any); ok {
			r.resolveKeyRef(configSourceSecret, namespace, ref, containerName, envName, sources, seen)
		}
	}
}

func (r *clusterConfigResolver) resolveKeyRef(
	kind, namespace string,
	ref map[string]any,
	containerName, envName string,
	sources *[]ConfigSource,
	seen map[string]struct{},
) {
	objectName, _ := ref["name"].(string)
	refKey, _ := ref["key"].(string)
	optional, _ := ref["optional"].(bool)
	if objectName == "" || refKey == "" {
		return
	}
	object, ok := r.fetchObject(kind, namespace, objectName, optional)
	if !ok {
		return
	}
	value, found := object.get(refKey)
	if !found {
		if !optional {
			r.addIssue(Issue{
				ClusterID:   r.cluster.ID,
				ClusterName: r.cluster.Name,
				Status:      StatusNotFound,
				Message: fmt.Sprintf(
					"%s %q in namespace %q does not contain key %q", kind, objectName, namespace, refKey,
				),
			})
		}
		return
	}
	if envNamesMatch(envName, r.key) || configKeysMatch(refKey, r.key) {
		matchedBy := configMatchedByKey
		if envNamesMatch(envName, r.key) {
			matchedBy = configMatchedByEnvName
		}
		r.addSource(sources, seen, ConfigSource{
			SourceType: kind,
			Name:       objectName,
			Key:        refKey,
			Container:  containerName,
			EnvName:    envName,
			Value:      value,
			Referenced: true,
			MatchedBy:  matchedBy,
		})
		return
	}
	if extracted, ok := extractConfigValueFromContent(value, r.key); ok {
		r.addSource(sources, seen, ConfigSource{
			SourceType: kind,
			Name:       objectName,
			Key:        refKey,
			Container:  containerName,
			EnvName:    envName,
			Value:      extracted,
			Referenced: true,
			MatchedBy:  configMatchedByContentPath,
		})
	}
}

func (r *clusterConfigResolver) resolveContainerEnvFrom(
	namespace, containerName string,
	container map[string]any,
	sources *[]ConfigSource,
	seen map[string]struct{},
) {
	envFrom, _ := container["envFrom"].([]any)
	for _, raw := range envFrom {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		prefix, _ := entry["prefix"].(string)
		if ref, ok := entry["configMapRef"].(map[string]any); ok {
			name, _ := ref["name"].(string)
			optional, _ := ref["optional"].(bool)
			r.scanObjectEntries(
				configSourceConfigMap, namespace, name, containerName, prefix, "",
				optional, true, sources, seen,
			)
		}
		if ref, ok := entry["secretRef"].(map[string]any); ok {
			name, _ := ref["name"].(string)
			optional, _ := ref["optional"].(bool)
			r.scanObjectEntries(
				configSourceSecret, namespace, name, containerName, prefix, "",
				optional, true, sources, seen,
			)
		}
	}
}

func (r *clusterConfigResolver) resolveVolumes(
	namespace string,
	podSpec map[string]any,
	mountPaths map[string]string,
	sources *[]ConfigSource,
	seen map[string]struct{},
) {
	volumes, _ := podSpec["volumes"].([]any)
	for _, raw := range volumes {
		volume, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		volumeName, _ := volume["name"].(string)
		mountPath := mountPaths[volumeName]
		if cm, ok := volume["configMap"].(map[string]any); ok {
			name, _ := cm["name"].(string)
			optional, _ := cm["optional"].(bool)
			r.scanObjectEntries(
				configSourceConfigMap, namespace, name, "", "", mountPath,
				optional, false, sources, seen,
			)
		}
		if sec, ok := volume["secret"].(map[string]any); ok {
			name, _ := sec["secretName"].(string)
			optional, _ := sec["optional"].(bool)
			r.scanObjectEntries(
				configSourceSecret, namespace, name, "", "", mountPath,
				optional, false, sources, seen,
			)
		}
		if projected, ok := volume["projected"].(map[string]any); ok {
			projectedSources, _ := projected["sources"].([]any)
			for _, rawSource := range projectedSources {
				source, ok := rawSource.(map[string]any)
				if !ok {
					continue
				}
				if cm, ok := source["configMap"].(map[string]any); ok {
					name, _ := cm["name"].(string)
					optional, _ := cm["optional"].(bool)
					r.scanObjectEntries(
						configSourceConfigMap, namespace, name, "", "", mountPath,
						optional, false, sources, seen,
					)
				}
				if sec, ok := source["secret"].(map[string]any); ok {
					name, _ := sec["name"].(string)
					optional, _ := sec["optional"].(bool)
					r.scanObjectEntries(
						configSourceSecret, namespace, name, "", "", mountPath,
						optional, false, sources, seen,
					)
				}
			}
		}
	}
}

func (r *clusterConfigResolver) scanObjectEntries(
	kind, namespace, name, containerName, envFromPrefix, mountPath string,
	optional, fromEnvFrom bool,
	sources *[]ConfigSource,
	seen map[string]struct{},
) {
	if name == "" {
		return
	}
	object, ok := r.fetchObject(kind, namespace, name, optional)
	if !ok {
		return
	}
	r.appendObjectSources(sources, seen, object, containerName, envFromPrefix, mountPath, fromEnvFrom, true)
}

func (r *clusterConfigResolver) appendObjectSources(
	sources *[]ConfigSource,
	seen map[string]struct{},
	object *configObject,
	containerName, envFromPrefix, mountPath string,
	fromEnvFrom, referenced bool,
) {
	for _, entry := range object.entries {
		if fromEnvFrom {
			envName := envFromPrefix + entry.key
			if envNamesMatch(envName, r.key) {
				r.addSource(sources, seen, ConfigSource{
					SourceType: object.kind,
					Name:       object.name,
					Key:        entry.key,
					Container:  containerName,
					EnvName:    envName,
					MountPath:  mountPath,
					Value:      entry.value,
					Referenced: referenced,
					MatchedBy:  configMatchedByEnvName,
				})
				continue
			}
		}
		if configKeysMatch(entry.key, r.key) {
			r.addSource(sources, seen, ConfigSource{
				SourceType: object.kind,
				Name:       object.name,
				Key:        entry.key,
				Container:  containerName,
				MountPath:  mountPath,
				Value:      entry.value,
				Referenced: referenced,
				MatchedBy:  configMatchedByKey,
			})
			continue
		}
		if extracted, ok := extractConfigValueFromContent(entry.value, r.key); ok {
			r.addSource(sources, seen, ConfigSource{
				SourceType: object.kind,
				Name:       object.name,
				Key:        entry.key,
				Container:  containerName,
				MountPath:  mountPath,
				Value:      extracted,
				Referenced: referenced,
				MatchedBy:  configMatchedByContentPath,
			})
		}
	}
}

func (r *clusterConfigResolver) resolveNameConventionFallback(
	namespace, workloadName string,
	sources *[]ConfigSource,
	seen map[string]struct{},
) {
	for _, kind := range []string{configSourceConfigMap, configSourceSecret} {
		items := r.fallbackList(namespace, kind)
		matched := 0
		for i := range items {
			item := items[i]
			if !configNameRelated(item.GetName(), workloadName) {
				continue
			}
			if matched >= maxConfigFallbackObjects {
				break
			}
			matched++
			object := configObjectFromUnstructured(kind, item)
			r.markChecked(kind, namespace, item.GetName())
			r.appendObjectSources(sources, seen, object, "", "", "", false, false)
		}
		if len(*sources) > 0 {
			return
		}
	}
}

func (r *clusterConfigResolver) fallbackList(namespace, kind string) []unstructured.Unstructured {
	cacheKey := namespace + "\x00" + kind
	if r.fallbackLoaded[namespace] {
		return r.fallbackItems[cacheKey]
	}
	r.fallbackLoaded[namespace] = true
	for _, listKind := range []string{configSourceConfigMap, configSourceSecret} {
		list, err := r.service.reader.ListResources(r.ctx, r.cluster.ID, listKind, namespace, nil)
		if err != nil {
			r.addIssue(issueFromError(r.cluster, err))
			continue
		}
		items := append([]unstructured.Unstructured(nil), list.Items...)
		sort.SliceStable(items, func(i, j int) bool {
			return items[i].GetName() < items[j].GetName()
		})
		r.fallbackItems[namespace+"\x00"+listKind] = items
	}
	return r.fallbackItems[cacheKey]
}

func (r *clusterConfigResolver) fetchObject(
	kind, namespace, name string,
	optional bool,
) (*configObject, bool) {
	cacheKey := kind + "\x00" + namespace + "\x00" + name
	if r.loaded[cacheKey] {
		object := r.objects[cacheKey]
		return object, object != nil
	}
	r.loaded[cacheKey] = true
	resource, err := r.service.reader.GetResource(r.ctx, r.cluster.ID, kind, namespace, name)
	if err != nil {
		status, retryable, message := classifyError(err)
		if optional && status == StatusNotFound {
			return nil, false
		}
		if status == StatusNotFound {
			message = fmt.Sprintf("%s %q was not found in namespace %q", kind, name, namespace)
		}
		r.addIssue(Issue{
			ClusterID:   r.cluster.ID,
			ClusterName: r.cluster.Name,
			Status:      status,
			Message:     message,
			Retryable:   retryable,
		})
		return nil, false
	}
	object := configObjectFromUnstructured(kind, *resource)
	r.objects[cacheKey] = object
	r.markChecked(kind, namespace, name)
	return object, true
}

func (r *clusterConfigResolver) markChecked(kind, namespace, name string) {
	key := kind + "\x00" + namespace + "\x00" + name
	if kind == configSourceSecret {
		r.secretsSet[key] = struct{}{}
	} else {
		r.configMapsSet[key] = struct{}{}
	}
}

func (r *clusterConfigResolver) addSource(
	sources *[]ConfigSource,
	seen map[string]struct{},
	source ConfigSource,
) {
	if source.SourceType == configSourceSecret && !r.includeSecretValues && source.Value != "" {
		source.Masked = true
		source.Value = maskedConfigValue
	}
	key := strings.Join([]string{
		source.SourceType, source.Name, source.Key, source.Container,
		source.EnvName, source.MountPath, source.MatchedBy, source.Value,
	}, "\x00")
	if _, exists := seen[key]; exists {
		return
	}
	seen[key] = struct{}{}
	*sources = append(*sources, source)
}

func (r *clusterConfigResolver) addIssue(issue Issue) {
	key := string(issue.Status) + "\x00" + issue.ClusterID + "\x00" + issue.Message
	if _, seen := r.issueSeen[key]; seen {
		return
	}
	r.issueSeen[key] = struct{}{}
	r.issues = append(r.issues, issue)
}

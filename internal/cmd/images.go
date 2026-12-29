// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026, Unikraft GmbH and The Unikraft CLI Authors.
// Licensed under the BSD-3-Clause License (the "License").
// You may not use this file except in compliance with the License.

package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/opencontainers/go-digest"
	"unikraft.com/cloud/sdk/controlplane"
	"unikraft.com/cloud/sdk/platform"
	"unikraft.com/cloud/sdk/platform/group"
	"unikraft.com/x/joinerrgroup"
	"unikraft.com/x/kingkong"
	"unikraft.com/x/log"

	imagespec "unikraft.com/x/image-spec"
	"unikraft.com/x/image-spec/reference"
	"unikraft.com/x/image-spec/schemes"

	"unikraft.com/cli/internal/images"
	"unikraft.com/cli/internal/multimetro"
	"unikraft.com/cli/internal/types"
	"unikraft.com/cli/pkg/config"
	"unikraft.com/cli/pkg/model"
	"unikraft.com/cli/pkg/model/cmd"
	xstdio "unikraft.com/x/stdio"
)

type ImagesCmd struct {
	cmd.ModelCmd[ImageEntry]

	Build  ImageBuildCmd   `cmd:"" help:"Build a Unikraft project into a container image."`
	Get    ImagesGetCmd    `cmd:"" help:"Inspect an image." aliases:"inspect,show"`
	Delete ImagesDeleteCmd `cmd:"" help:"Remove an image." aliases:"rm,remove"`
	Copy   ImagesCopyCmd   `cmd:"" help:"Copy images."`
	List   ImagesListCmd   `cmd:"" help:"List images." aliases:"ls"`

	Edit  cmd.ModelEditCmd[ImageCache] `cmd:"" help:"Pin, unpin or change the autokill of a cached image." set:"name=image-cache" set:"names=image-caches"`
	Pin   ImagesPinCmd                 `cmd:"" help:"Pull an image on metros and pin it in the cache. Needs the image_manager permission."`
	Unpin ImagesUnpinCmd               `cmd:"" help:"Unpin a cached image on metros. Needs the image_manager permission."`
}

type Image struct {
	Ref    types.ImageRef `field:",short" help:"Image reference, such as user/app:tag."`
	Digest digest.Digest  `field:",long" help:"Content digest of the image."`

	Config   ImageConfig   `field:",embed" help:"Runtime configuration of the image."`
	Metadata ImageMetadata `field:",long,embed" help:"Image metadata."`

	Kernel      *ImageFile  `field:",long,embed" help:"Kernel of the image."`
	KernelDebug *ImageFile  `field:"kernel-dbg,long,embed" help:"Kernel of the image with debug symbols."`
	Initrd      *ImageFile  `field:",long,embed" help:"Initial ramdisk of the image."`
	Roms        []ImageFile `field:",long,embed" help:"ROMs packaged with the image."`

	Image imagespec.Image `field:"-" json:"image"`
}

type ImageConfig struct {
	Platform types.Platform `field:",short" help:"Platform the image is built for."`

	Entrypoint []string          `field:",long" help:"Entrypoint of the image, which runs in front of the command-line arguments."`
	Cmd        []string          `field:",long" help:"Default command-line arguments of the image."`
	WorkingDir string            `field:"workdir,long" help:"Working directory of the image."`
	Env        map[string]string `field:",long" help:"Environment variables set by the image."`
}

type imageNamespacesKey struct{}

type ImageMetadata struct {
	Author  string     `field:",long" help:"Author of the image."`
	Created *time.Time `field:",long" help:"Creation time."`
}

type ImageFile struct {
	Digest      digest.Digest     `field:",long" help:"Digest of the image layer holding the file."`
	MediaType   string            `field:",long" help:"Media type of the image layer holding the file."`
	Annotations map[string]string `field:",long" help:"Annotations of the image layer holding the file."`
	Size        types.SizeBytes   `field:",long" help:"Size of the image layer holding the file."`
}

func (Image) Type() model.Type {
	return model.Type{
		Name:  "image",
		Names: "images",
	}
}

func (i Image) Key() model.Key {
	return model.StringKey(i.Ref.String())
}

func (i Image) Raw() any {
	return i.Image.Descriptor
}

func (i Image) Fields(ctx context.Context) ([]model.Field, error) {
	result, err := model.FieldsFromStruct(i)
	if err != nil {
		return nil, err
	}
	return linkImageToConsole(ctx, result, i.Ref, i.Digest), nil
}

// linkImageToConsole is linkToConsole for the ref field of an image. Only
// images in the organization's namespace of the registry have a page.
func linkImageToConsole(ctx context.Context, fields []model.Field, ref types.ImageRef, dgst digest.Digest) []model.Field {
	profile, _ := config.G(ctx).CurrentProfile()
	return linkFieldToConsole(ctx, fields, "ref", profile, imageConsolePath(profile, ref.Reference(), dgst)...)
}

func imageConsolePath(profile *config.Profile, ref reference.Reference, dgst digest.Digest) []string {
	if profile == nil || ref.IsZero() || !images.IsUnikraftRegistry(profile, ref.Domain()) {
		return nil
	}
	repo, ok := strings.CutPrefix(ref.Path(), profile.Organization+"/")
	if !ok {
		return nil
	}
	if tag := ref.Tag(); tag != "" {
		return []string{"images", repo, "tag", tag}
	}
	if dgst = cmp.Or(ref.Digest(), dgst); dgst != "" {
		return []string{"images", repo, "sha256", dgst.Encoded()}
	}
	return nil
}

func imageFileFrom(file imagespec.File) *ImageFile {
	if file == nil {
		return nil
	}
	desc, _ := file.Source()
	return &ImageFile{
		Digest:      desc.Digest,
		MediaType:   desc.MediaType,
		Annotations: desc.Annotations,
		Size:        types.SizeBytes(desc.Size),
	}
}

func imageRomsFrom(files []imagespec.File) []ImageFile {
	if len(files) == 0 {
		return nil
	}
	roms := make([]ImageFile, 0, len(files))
	for _, file := range files {
		rom := imageFileFrom(file)
		if rom == nil {
			continue
		}
		roms = append(roms, *rom)
	}
	if len(roms) == 0 {
		return nil
	}
	return roms
}

func (Image) Get(ctx context.Context, keys []string) ([]model.Model, error) {
	access, err := images.Accessor(ctx)
	if err != nil {
		return nil, err
	}

	perKey := make([][]model.Model, len(keys))
	missing := make([]bool, len(keys))
	eg := joinerrgroup.Group{}
	for i, key := range keys {
		eg.Go(func() error {
			src, err := imageLocation(ctx, key)
			if err != nil {
				return fmt.Errorf("parsing image reference %q: %w", key, err)
			}
			res, err := access.Resolve(ctx, src)
			if errdefs.IsNotFound(err) {
				missing[i] = true
				return nil
			}
			if err != nil {
				return fmt.Errorf("failed to resolve image %q: %w", key, err)
			}
			imgs, err := access.LoadAll(ctx, res, imagespec.Platforms())
			if err != nil {
				return fmt.Errorf("failed to load image %q: %w", key, err)
			}
			defer func() {
				for _, img := range imgs {
					img.Close()
				}
			}()

			for _, img := range imgs {
				config := img.Image
				envs := make(map[string]string, len(config.Config.Env))
				for _, entry := range config.Config.Env {
					if key, val, ok := strings.Cut(entry, "="); ok {
						envs[key] = val
					}
				}

				meta := img.Metadata()
				resource := Image{
					Ref:    types.NewImageRef(img.Reference),
					Digest: img.Descriptor.Digest,
					Config: ImageConfig{
						Entrypoint: config.Config.Entrypoint,
						Cmd:        config.Config.Cmd,
						WorkingDir: config.Config.WorkingDir,
						Env:        envs,
						Platform:   types.Platform(config.Platform),
					},
					Metadata: ImageMetadata{
						Author:  meta.Author,
						Created: meta.Created,
					},
					Kernel:      imageFileFrom(img.Kernel),
					KernelDebug: imageFileFrom(img.KernelDebug),
					Initrd:      imageFileFrom(img.Initrd),
					Roms:        imageRomsFrom(img.Roms),
					Image:       *img,
				}
				perKey[i] = append(perKey[i], &resource)
			}
			return nil
		})
	}
	err = errors.Join(eg.Wait(), imagesNotFound(keys, missing))
	return slices.Concat(perKey...), err
}

func (Image) Delete(ctx context.Context, keys []string) error {
	access, err := images.Accessor(ctx)
	if err != nil {
		return err
	}

	missing := make([]bool, len(keys))
	eg := joinerrgroup.Group{}
	for i, key := range keys {
		eg.Go(func() error {
			uri, err := imageLocation(ctx, key)
			if err != nil {
				return fmt.Errorf("parsing image reference %q: %w", key, err)
			}
			if err := access.Delete(ctx, uri); err != nil {
				if errdefs.IsNotFound(err) {
					missing[i] = true
					return nil
				}
				return fmt.Errorf("deleting image %q: %w", key, err)
			}

			return nil
		})
	}
	return errors.Join(eg.Wait(), imagesNotFound(keys, missing))
}

// imageLocation parses key as GuessLocation does. A hosted server takes only
// registry references: the other locations are its own files, or addresses
// that the caller picks. It does not look at its files to tell them apart.
func imageLocation(ctx context.Context, key string) (*imagespec.Location, error) {
	if !hosted(ctx) {
		return imagespec.GuessLocation(key)
	}
	src, err := imagespec.ParseLocationDefault(key)
	if err == nil && src.Scheme != schemes.OCI {
		err = fmt.Errorf("the server takes only registry references, not %s", src.Scheme)
	}
	return src, err
}

// imagesNotFound returns one not-found error for every missing key, so that
// errors.As sees all of them rather than only the first.
func imagesNotFound(keys []string, missing []bool) error {
	var refs group.Refs
	for i, key := range keys {
		if missing[i] {
			refs = append(refs, group.Ref{Name: key})
		}
	}
	if len(refs) == 0 {
		return nil
	}
	return multimetro.NotFound(group.ErrRefNotFound{Refs: refs})
}

func (Image) Examples() map[cmd.CmdType][]kingkong.Example {
	return map[cmd.CmdType][]kingkong.Example{
		cmd.CmdTypeGet: {
			{
				Description: "Inspect an image by tag",
				Commands:    []string{"unikraft image get nginx:latest"},
			},
			{
				Description: "Show the metros where an image is cached and pinned",
				Commands:    []string{"unikraft image get --cache docker.io/library/nginx:1.27"},
			},
		},
		cmd.CmdTypeList: {
			{
				Description: "List all images",
				Commands:    []string{"unikraft image list"},
			},
			{
				Description: "Filter images by reference",
				Commands:    []string{`unikraft image list --filter 'ref~="/nginx"'`},
			},
			{
				Description: "List the images cached on your metros",
				Commands:    []string{"unikraft image list --cache"},
			},
			{
				Description: "List the images pinned on a metro",
				Commands:    []string{`unikraft image list --cache --filter 'pinned.*==fra'`},
			},
		},
		cmd.CmdTypeDelete: {
			{
				Description: "Delete a remote image",
				Commands:    []string{"unikraft image delete unikraft.io/official/nginx:latest"},
			},
		},
	}
}

type ImageEntry struct {
	Ref    types.ImageRef `field:",short" help:"Image reference, such as user/app:tag."`
	Digest digest.Digest  `field:",short" help:"Content digest of the image."`

	Namespace string `help:"First path segment of the reference, usually the organization."`

	Canonical reference.Reference `field:"-"`

	controlplaneImage *controlplane.Image
	platformImage     *platform.Image
}

func (ImageEntry) Type() model.Type {
	return model.Type{
		Name:  "image",
		Names: "images",
	}
}

func (i ImageEntry) Key() model.Key {
	return model.StringKey(i.Ref.String())
}

func (i ImageEntry) Raw() any {
	if i.controlplaneImage != nil {
		return i.controlplaneImage
	}
	if i.platformImage != nil {
		return i.platformImage
	}
	return nil
}

func (i ImageEntry) Fields(ctx context.Context) ([]model.Field, error) {
	result, err := model.FieldsFromStruct(i)
	if err != nil {
		return nil, err
	}
	return linkImageToConsole(ctx, result, i.Ref, i.Digest), nil
}

func (ImageEntry) Examples() map[cmd.CmdType][]kingkong.Example {
	return Image{}.Examples()
}

func (ImageEntry) List(ctx context.Context) ([]model.Model, error) {
	client, err := multimetro.NewControlClient(ctx)
	if err != nil {
		return nil, err
	}

	var controlplaneResults, platformResults []model.Model

	eg, ctx := joinerrgroup.WithContext(ctx)
	eg.Go(func() error {
		log.G(ctx).Trace().Msg("listing images from controlplane")
		namespaces, _ := ctx.Value(imageNamespacesKey{}).([]string)
		resp, err := client.ListImages(ctx, controlplane.ListImagesOpts{
			Details:   new(true),
			Namespace: namespaces,
		})
		if err != nil {
			return err
		}
		if resp.Data == nil {
			return nil
		}

		var errs []error
		for _, image := range resp.Data.Images {
			entries, err := ImageEntry{}.loadFromControlplane(image)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			for _, entry := range entries {
				controlplaneResults = append(controlplaneResults, entry)
			}
		}
		// An image the CLI cannot interpret is warned about and skipped rather
		// than taking the whole listing down with it.
		if len(errs) > 0 && len(errs) == len(resp.Data.Images) {
			return errors.Join(errs...)
		}
		for _, err := range errs {
			log.G(ctx).Warn().Err(err).Msg("skipping image")
		}
		return nil
	})
	eg.Go(func() error {
		var err error
		platformResults, err = listPlatformImages(ctx)
		return err
	})
	if err := eg.Wait(); err != nil {
		return nil, err
	}

	// Deduplicate on the wire identity rather than the reference.
	seen := make(map[string]struct{}, len(controlplaneResults))
	for _, r := range controlplaneResults {
		seen[r.(ImageEntry).Ref.String()] = struct{}{}
	}
	results := controlplaneResults
	for _, r := range platformResults {
		ref := r.(ImageEntry).Ref.String()
		if _, ok := seen[ref]; ok {
			continue
		}
		seen[ref] = struct{}{}
		results = append(results, r)
	}

	return results, nil
}

func listPlatformImages(ctx context.Context) ([]model.Model, error) {
	g, err := multimetro.NewClient(ctx)
	if _, ok := errors.AsType[multimetro.ErrNoMetros](err); ok {
		log.G(ctx).Trace().Err(err).Msg("skipping image-store listing")
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	namespaces, _ := ctx.Value(imageNamespacesKey{}).([]string)

	return group.CollectAllSlices(ctx, g, func(ctx context.Context, c multimetro.MetroClient) ([]model.Model, error) {
		log.G(ctx).Trace().Msg("listing images from image-store")

		resp, err := c.GetImageStore(ctx, platform.GetImageStoreOpts{})
		if err != nil {
			log.G(ctx).Warn().Err(err).Msg("image-store listing failed, falling back to /v1/images")
			var fallbackErr error
			resp, fallbackErr = c.GetImages(ctx, nil, platform.GetImagesOpts{})
			if fallbackErr != nil {
				log.G(ctx).Trace().Err(fallbackErr).Msg("skipping image listing")
				return nil, nil
			}
		}

		var results []model.Model
		var errs []error
		if resp.Data != nil {
			for _, image := range resp.Data.Images {
				entries, err := ImageEntry{}.loadFromPlatform(image, &c.Metro)
				if err != nil {
					errs = append(errs, err)
					continue
				}
				for _, entry := range entries {
					if len(namespaces) > 0 && !slices.Contains(namespaces, entry.Namespace) {
						continue
					}
					results = append(results, entry)
				}
			}
		}
		return results, errors.Join(errs...)
	})
}

// imageKey addresses an image being looked up.
type imageKey struct {
	ref reference.Reference
}

// String returns the identifier the caller addressed the image by.
func (k imageKey) String() string {
	return k.ref.String()
}

// matches reports whether entry is the image k addresses.
func (k imageKey) matches(entry ImageEntry) bool {
	subject := entry.Ref.Reference()
	// A key naming a digest only matches the digest form, so prefer it where
	// there is one.
	if !entry.Canonical.IsZero() {
		subject = entry.Canonical
	}
	return subject.Matches(k.ref)
}

func (ImageEntry) Get(ctx context.Context, keys []string) ([]model.Model, error) {
	client, err := multimetro.NewControlClient(ctx)
	if err != nil {
		return nil, err
	}

	normalizedKeys := make([]imageKey, 0, len(keys))
	for _, key := range keys {
		parsed, err := images.ParseRef(key)
		if err != nil {
			return nil, fmt.Errorf("could not parse image key %q: %w", key, err)
		}
		normalizedKeys = append(normalizedKeys, imageKey{ref: parsed})
	}

	log.G(ctx).Trace().Msg("getting images")
	resp, err := client.ListImages(ctx, controlplane.ListImagesOpts{Details: new(true)})
	if err != nil {
		return nil, err
	}

	found := make(map[string]struct{}, len(normalizedKeys))
	var results []model.Model
	var errs []error
	if resp.Data != nil {
		for _, image := range resp.Data.Images {
			entries, err := ImageEntry{}.loadFromControlplane(image)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			for _, key := range normalizedKeys {
				if _, ok := found[key.String()]; ok {
					continue
				}
				for _, entry := range entries {
					if key.matches(entry) {
						found[key.String()] = struct{}{}
						results = append(results, entry)
						break
					}
				}
			}
		}
	}

	platformResults, platformErr := listPlatformImages(ctx)
	if platformErr != nil {
		errs = append(errs, platformErr)
	}
	for _, r := range platformResults {
		entry := r.(ImageEntry)
		for _, key := range normalizedKeys {
			if _, ok := found[key.String()]; ok {
				continue
			}
			if key.matches(entry) {
				found[key.String()] = struct{}{}
				results = append(results, r)
				break
			}
		}
	}

	missing := make(group.Refs, 0, len(normalizedKeys))
	for _, key := range normalizedKeys {
		if _, ok := found[key.String()]; ok {
			continue
		}
		missing = append(missing, group.Ref{Name: key.String()})
	}
	var missingErr error
	if len(missing) > 0 {
		missingErr = multimetro.NotFound(group.ErrRefNotFound{Refs: missing})
	}
	return results, errors.Join(errors.Join(errs...), missingErr)
}

func (ImageEntry) loadFromControlplane(image controlplane.Image) ([]ImageEntry, error) {
	name := strings.TrimSpace(image.Name)
	if name == "" {
		return nil, fmt.Errorf("image has no name")
	}
	parsed, err := images.ParseRef(name)
	if err != nil {
		return nil, fmt.Errorf("could not parse image name %q: %w", name, err)
	}
	if parsed.Scheme().IsHTTP() {
		// A layout served over HTTP is addressed by its URI alone.
		return []ImageEntry{{
			controlplaneImage: &image,
			Digest:            parsed.Digest(),
			Ref:               types.NewImageRef(parsed),
		}}, nil
	}
	baseDigest := parsed.Digest()
	base := parsed.WithoutTag().WithoutDigest()

	if len(image.Tags) == 0 {
		return nil, nil
	}

	tagged := make([]reference.Reference, 0, len(image.Tags))
	tagDigests := make(map[string]digest.Digest, len(image.Tags))
	for _, tag := range image.Tags {
		tagName := strings.TrimSpace(tag.Name)
		if tagName == "" {
			continue
		}

		var taggedRef reference.Reference
		if strings.Contains(tagName, "/") || strings.Contains(tagName, ":") {
			if ref, err := images.ParseRef(tagName); err == nil && !ref.Scheme().IsHTTP() {
				if ref = ref.WithDefaultTag(); ref.Tag() != "" {
					taggedRef = ref
				}
			}
		}
		if taggedRef.IsZero() {
			ref, err := base.WithTag(tagName)
			if err != nil {
				return nil, fmt.Errorf("could not parse image tag %q: %w", tagName, err)
			}
			taggedRef = ref
		}

		tagged = append(tagged, taggedRef)
		digestStr := strings.TrimSpace(tag.Digest)
		if digestStr != "" {
			tagDigest, err := digest.Parse(digestStr)
			if err != nil {
				return nil, fmt.Errorf("could not parse digest %q for tag %q: %w", digestStr, tagName, err)
			}
			tagDigests[taggedRef.Tag()] = tagDigest
		}
	}

	if len(tagged) == 0 {
		return nil, nil
	}

	// Move latest to front if present.
	if idx := slices.IndexFunc(tagged, func(t reference.Reference) bool {
		return t.Tag() == "latest"
	}); idx > 0 {
		latest := tagged[idx]
		tagged = slices.Insert(slices.Delete(tagged, idx, idx+1), 0, latest)
	}

	if len(tagged) == 0 {
		return nil, nil
	}

	results := make([]ImageEntry, 0, len(tagged))
	for _, tag := range tagged {
		tagDigest := tagDigests[tag.Tag()]
		if tagDigest == "" {
			tagDigest = baseDigest
		}

		result := ImageEntry{
			controlplaneImage: &image,
			Digest:            tagDigest,
		}
		if tagDigest != "" {
			canonical, err := tag.WithDigest(tagDigest)
			if err != nil {
				return nil, fmt.Errorf("could not create image canonical reference: %w", err)
			}
			result.Canonical = canonical
		}
		result.Ref = types.NewImageRef(tag)
		if ns, _, ok := strings.Cut(tag.Path(), "/"); ok {
			result.Namespace = ns
		}
		results = append(results, result)
	}
	return results, nil
}

func (ImageEntry) loadFromPlatform(image platform.Image, metro *config.Metro) ([]ImageEntry, error) {
	url := strings.TrimSpace(image.Url)
	if url == "" {
		return nil, fmt.Errorf("platform image has no url")
	}
	parsedRef, err := images.ParseRefMetro(metro, url)
	if err != nil {
		return nil, fmt.Errorf("could not parse platform image url %q: %w", url, err)
	}
	baseDigest := parsedRef.Digest()

	if parsedRef.Scheme().IsHTTP() {
		// A layout served over HTTP is addressed by its URI alone.
		return []ImageEntry{{
			platformImage: &image,
			Digest:        baseDigest,
			Ref:           types.NewImageRef(parsedRef),
		}}, nil
	}

	// Whatever the URL names, the image is served from the metro's own index.
	base, err := parsedRef.WithoutTag().WithoutDigest().WithDomain(metro.Index().Host)
	if err != nil {
		return nil, fmt.Errorf("could not construct platform image ref: %w", err)
	}

	tagged, err := platformTags(base, image.Tags)
	if err != nil {
		return nil, err
	}

	// Move latest to front if present.
	if idx := slices.IndexFunc(tagged, func(t reference.Reference) bool {
		return t.Tag() == "latest"
	}); idx > 0 {
		latest := tagged[idx]
		tagged = slices.Insert(slices.Delete(tagged, idx, idx+1), 0, latest)
	}

	if len(tagged) == 0 {
		// No tags means the image is dangling; skip it.
		return nil, nil
	}

	results := make([]ImageEntry, 0, len(tagged))
	for _, tag := range tagged {
		result := ImageEntry{
			platformImage: &image,
			Digest:        baseDigest,
		}
		if baseDigest != "" {
			canonical, err := tag.WithDigest(baseDigest)
			if err != nil {
				return nil, fmt.Errorf("could not create image canonical reference: %w", err)
			}
			result.Canonical = canonical
		}
		result.Ref = types.NewImageRef(tag)
		if ns, _, ok := strings.Cut(tag.Path(), "/"); ok {
			result.Namespace = ns
		}
		results = append(results, result)
	}
	return results, nil
}

// platformTags returns base with each tag of a platform image. Digest entries
// and empty tags give no reference.
func platformTags(base reference.Reference, tags []string) ([]reference.Reference, error) {
	var tagged []reference.Reference
	for _, tag := range tags {
		if strings.HasPrefix(tag, "sha256:") {
			// Digest entry, not a tag.
			continue
		}

		var tagVal string
		if strings.Contains(tag, ":") {
			// Legacy format: "image:tag"
			_, tagVal, _ = strings.Cut(tag, ":")
			if strings.HasPrefix(tagVal, "sha256:") {
				continue
			}
		} else {
			// Raw tag format from /v1/image-store
			tagVal = tag
		}
		if tagVal == "" {
			continue
		}
		ref, err := base.WithTag(tagVal)
		if err != nil {
			return nil, fmt.Errorf("could not parse platform image tag %q: %w", tag, err)
		}
		tagged = append(tagged, ref)
	}
	return tagged, nil
}

type ImagesGetCmd struct {
	cmd.ModelGetCmd[Image]
	Insecure []string `xor:"cache" help:"Allow insecure (HTTP/unverified TLS) connections to registries. Specify hostnames to restrict, or omit to apply to all." type:"optional"`
	Cache    bool     `xor:"cache" help:"Show the image in the node cache, with the fields active, pinned and autokill."`
}

func (c *ImagesGetCmd) Run(ctx context.Context, stdio xstdio.Stdio) error {
	if c.Cache {
		cached := cmd.ModelGetCmd[ImageCache]{
			Targets:    c.Targets,
			Watch:      c.Watch,
			FormatOpts: c.FormatOpts,
		}
		return cached.Run(ctx, stdio, nil)
	}
	if c.Insecure != nil {
		var opts []images.AccessorOpt
		if len(c.Insecure) > 0 {
			opts = append(opts, images.WithInsecureRegistry(c.Insecure...))
		} else {
			opts = append(opts, images.WithInsecureRegistries())
		}
		ctx = images.WithInsecureContext(ctx, opts...)
	}
	return c.ModelGetCmd.Run(ctx, stdio, nil)
}

type ImagesDeleteCmd struct {
	cmd.ModelRemoveCmd[Image]
	Insecure []string `help:"Allow insecure (HTTP/unverified TLS) connections to registries. Specify hostnames to restrict, or omit to apply to all." type:"optional"`
}

func (c *ImagesDeleteCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	if c.Insecure != nil {
		var opts []images.AccessorOpt
		if len(c.Insecure) > 0 {
			opts = append(opts, images.WithInsecureRegistry(c.Insecure...))
		} else {
			opts = append(opts, images.WithInsecureRegistries())
		}
		ctx = images.WithInsecureContext(ctx, opts...)
	}
	// HACK: don't partition-filter the delete: image references may not match the
	// canonical form stored in the partition. The partition teardown handles cleanup
	// of images that weren't manually deleted.
	return c.ModelRemoveCmd.Run(ctx, stdio, nil)
}

type ImagesCopyCmd struct {
	Source string `arg:"" help:"Source image reference."`
	Dest   string `arg:"" help:"Destination image reference."`

	Insecure []string `help:"Allow insecure (HTTP/unverified TLS) connections to registries. Specify hostnames to restrict, or omit to apply to all." type:"optional"`
}

func (cmd ImagesCopyCmd) Examples() []kingkong.Example {
	return []kingkong.Example{
		{
			Description: "Create a copy of an image",
			Commands: []string{
				"unikraft image copy unikraft.io/official/nginx:latest unikraft.io/my-user/my-nginx",
			},
		},
		{
			Description: "Upload a local image to a remote registry",
			Commands: []string{
				"unikraft image copy ./my-local-image.tar unikraft.io/my-user/my-image:1.0.0",
			},
		},
		{
			Description: "Download an image from a remote registry",
			Commands: []string{
				"unikraft image copy unikraft.io/official/redis:latest ./my-redis-image.tar",
			},
		},
	}
}

func (cmd ImagesCopyCmd) Run(ctx context.Context, partition *model.Partition) error {
	var opts []images.AccessorOpt
	if cmd.Insecure != nil {
		if len(cmd.Insecure) > 0 {
			opts = append(opts, images.WithInsecureRegistry(cmd.Insecure...))
		} else {
			opts = append(opts, images.WithInsecureRegistries())
		}
	}

	access, err := images.Accessor(ctx, opts...)
	if err != nil {
		return err
	}

	src, err := imagespec.GuessLocation(cmd.Source)
	if err != nil {
		return fmt.Errorf("parsing source image reference: %w", err)
	}
	dest, err := imagespec.GuessLocation(cmd.Dest)
	if err != nil {
		return fmt.Errorf("parsing destination image reference: %w", err)
	}

	res, err := access.Resolve(ctx, src)
	if err != nil {
		return fmt.Errorf("resolving source image: %w", err)
	}
	if _, err := access.Copy(ctx, res, dest, nil); err != nil {
		return fmt.Errorf("copying image: %w", err)
	}

	if partition != nil && dest.Scheme == schemes.OCI {
		if err := addImageToPartition(ctx, partition, dest.Path); err != nil {
			return fmt.Errorf("adding copied image to partition: %w", err)
		}
	}

	return nil
}

type ImagesListCmd struct {
	cmd.ModelListCmd[ImageEntry]

	Namespace []string `xor:"cache" help:"Only list images in this namespace."`
	Cache     bool     `xor:"cache" help:"List the images in the node cache of each metro, with the fields active, pinned and autokill."`
}

func (c *ImagesListCmd) Run(ctx context.Context, stdio xstdio.Stdio, partition *model.Partition) error {
	if c.Cache {
		cached := cmd.ModelListCmd[ImageCache]{
			Targets:    c.Targets,
			Filter:     c.Filter,
			Watch:      c.Watch,
			Sort:       c.Sort,
			Limit:      c.Limit,
			FormatOpts: c.FormatOpts,
		}
		return cached.Run(ctx, stdio, partition)
	}
	return c.ModelListCmd.Run(context.WithValue(ctx, imageNamespacesKey{}, c.Namespace), stdio, partition)
}

// addImageToPartition registers an image reference with the partition so it gets
// cleaned up during teardown.
func addImageToPartition(ctx context.Context, partition *model.Partition, ref string) error {
	parsed, err := images.ParseRef(ref)
	if err != nil {
		return fmt.Errorf("parsing image reference %q: %w", ref, err)
	}
	img := &Image{
		Ref: types.NewImageRef(parsed),
	}
	return partition.Add(ctx, img)
}

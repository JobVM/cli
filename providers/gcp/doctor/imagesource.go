// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import "strings"

// PublicImageRepo is the primary source of the public controller image
// (terraform/release.tf, release_image_repo).
const PublicImageRepo = "ghcr.io/jobvm/controller"

// PublicImageMirrors have the same tags and digests as PublicImageRepo
// (scripts/release.sh). Docker shows a Docker Hub image also without the
// docker.io/ host.
var PublicImageMirrors = []string{"docker.io/jobvm/controller", "index.docker.io/jobvm/controller", "quay.io/jobvm/controller"}

// ImageSource tells where the controller image of an install comes from.
type ImageSource struct {
	// Kind is "public" (ghcr.io), "mirror" (Docker Hub or Quay), "proxy"
	// (the Artifact Registry remote repository NAME-images of
	// controller_image_proxy), "registry" (another Artifact Registry
	// image) or "other".
	Kind string
	// Public is true for the public JobVM image: public, mirror or proxy.
	Public bool
	// Digest is the sha256:... digest of the reference, "" for a tag.
	Digest string
}

// String is the text for the doctor details.
func (s ImageSource) String() string {
	pin := "pinned by digest"
	if s.Digest == "" {
		pin = "a tag, not a digest"
	}
	switch s.Kind {
	case "public":
		return "the public JobVM image on ghcr.io, " + pin
	case "mirror":
		return "a mirror of the public JobVM image (Docker Hub or Quay), " + pin
	case "proxy":
		return "the public JobVM image through the remote repository of this project (controller_image_proxy, upstream ghcr.io), " + pin
	case "registry":
		return "an Artifact Registry image, " + pin
	}
	return "an image of another registry, " + pin
}

// ClassifyImage returns the source of an image reference.
func ClassifyImage(img string) ImageSource {
	name, digest := img, ""
	if i := strings.Index(img, "@"); i >= 0 {
		name, digest = img[:i], img[i+1:]
	} else if i := strings.LastIndex(img, ":"); i > strings.LastIndex(img, "/") {
		name = img[:i]
	}
	if !strings.HasPrefix(digest, "sha256:") {
		digest = ""
	}
	s := ImageSource{Kind: "other", Digest: digest}
	switch {
	case name == PublicImageRepo:
		s.Kind, s.Public = "public", true
	case name == "jobvm/controller":
		s.Kind, s.Public = "mirror", true
	default:
		for _, m := range PublicImageMirrors {
			if name == m {
				s.Kind, s.Public = "mirror", true
			}
		}
	}
	if s.Kind != "other" {
		return s
	}
	host, rest, _ := strings.Cut(name, "/")
	if strings.HasSuffix(host, "-docker.pkg.dev") {
		s.Kind = "registry"
		// PROJECT/NAME-images/jobvm/controller: the proxy of release.tf.
		if parts := strings.SplitN(rest, "/", 3); len(parts) == 3 && strings.HasSuffix(parts[1], "-images") && parts[2] == "jobvm/controller" {
			s.Kind, s.Public = "proxy", true
		}
	}
	return s
}

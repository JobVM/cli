// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"

	"golang.org/x/oauth2/google"
)

// The Google provider and the gcs backend of Terraform and OpenTofu do not
// use the gcloud login. They need Application Default Credentials (ADC)
// or one of the variables in iacCredVars. The doctor (gcpdoctor.NewHTTPAPI)
// also accepts a token of "gcloud auth print-access-token". Without ADC,
// the preflight passes and "tofu init" fails. jobvm install closes this
// gap: it gives the binary a gcloud token in GOOGLE_OAUTH_ACCESS_TOKEN.

// iacCreds is the credential route of the Terraform or OpenTofu binary.
type iacCreds int

const (
	// credsOwn: the user gives the credentials (a variable or ADC).
	// jobvm install adds nothing.
	credsOwn iacCreds = iota
	// credsGcloud: no ADC. jobvm install sets GOOGLE_OAUTH_ACCESS_TOKEN
	// to a gcloud token in the environment of the binary only.
	credsGcloud
	// credsNone: no ADC and no gcloud token.
	credsNone
)

// adcFix is the fix when no credential route works.
const adcFix = "gcloud auth application-default login"

// iacCredVars are the variables that give the Google provider or the gcs
// backend credentials. When one is set, jobvm install adds nothing.
var iacCredVars = []string{
	"GOOGLE_OAUTH_ACCESS_TOKEN",
	"GOOGLE_CREDENTIALS",
	"GOOGLE_APPLICATION_CREDENTIALS",
	"GOOGLE_CLOUD_KEYFILE_JSON",
	"GCLOUD_KEYFILE_JSON",
}

// Tests replace these.
var (
	// adcFound reports ADC: the ADC file of gcloud, or the metadata
	// server. It uses the rules of the doctor API client.
	adcFound = func(ctx context.Context) bool {
		_, err := google.FindDefaultCredentials(ctx, "https://www.googleapis.com/auth/cloud-platform")
		return err == nil
	}
	// gcloudToken returns a token of "gcloud auth print-access-token".
	// The error never holds the token.
	gcloudToken = func(ctx context.Context) (string, error) {
		cmd := exec.CommandContext(ctx, "gcloud", "auth", "print-access-token")
		cmd.Stderr = io.Discard
		out, err := cmd.Output()
		if err != nil {
			return "", errors.New("gcloud auth print-access-token failed")
		}
		tok := strings.TrimSpace(string(out))
		if tok == "" || strings.ContainsAny(tok, " \n\t") {
			return "", errors.New("gcloud auth print-access-token gave no token")
		}
		return tok, nil
	}
)

// resolveCreds finds the credential route of the binary and prints it.
// It never prints the token.
func (i *installer) resolveCreds(ctx context.Context) iacCreds {
	for _, v := range iacCredVars {
		if os.Getenv(v) != "" {
			i.say("credentials for %s: %s (from your environment)", i.o.IaC, v)
			return credsOwn
		}
	}
	if adcFound(ctx) {
		i.say("credentials for %s: Application Default Credentials", i.o.IaC)
		return credsOwn
	}
	if _, err := gcloudToken(ctx); err == nil {
		i.say("credentials for %s: no Application Default Credentials; %s gives %s a gcloud access token in its environment only", i.o.IaC, i.cmdName(), i.o.IaC)
		i.say("for your own %s commands in this folder, run: %s", i.o.IaC, adcFix)
		return credsGcloud
	}
	i.say("credentials for %s: none found (no Application Default Credentials and no gcloud login). Fix: %s", i.o.IaC, adcFix)
	return credsNone
}

// runIaC runs the binary in the install folder. With credsGcloud it gets
// a new gcloud token for each call (a token expires after about 1 hour)
// and puts it in the environment of the child process only.
func (i *installer) runIaC(ctx context.Context, stdout, stderr io.Writer, args ...string) (int, error) {
	var env []string
	if i.creds == credsGcloud {
		if tok, err := gcloudToken(ctx); err == nil {
			env = []string{"GOOGLE_OAUTH_ACCESS_TOKEN=" + tok}
		}
	}
	// A kill can leave a lock or a broken state. At a terminal, the tool gets
	// Ctrl-C itself and stops in the correct way. After another signal, jobvm
	// waits for the tool.
	return i.run.Run(context.WithoutCancel(ctx), i.o.Dir, env, stdout, stderr, i.o.IaC, args...)
}

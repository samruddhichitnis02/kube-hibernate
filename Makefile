# make all      cluster, deployment, all experiments, charts, GIFs, README (finished steps are skipped)
# make test     Go unit tests and controller tests; no GPU and no cluster needed
#
# On Windows run it from Git Bash through:  bash scripts/all.sh
SHELL := /bin/bash
PY ?= $(shell [ -x /opt/khvenv/bin/python ] && echo /opt/khvenv/bin/python || echo python3)
CONTROLLER_GEN = go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.23.0
SETUP_ENVTEST = go run sigs.k8s.io/controller-runtime/tools/setup-envtest@release-0.25

.PHONY: all setup deploy e2e experiments grafana report verify test test-unit test-controller lint generate
all: setup deploy e2e experiments grafana report verify

setup:
	bash scripts/setup/01_base.sh
	bash scripts/setup/02_tools.sh
	bash scripts/setup/03_models.sh
	bash scripts/setup/04_cluster.sh
	bash scripts/setup/05_images.sh
	[ -x /opt/khvenv/bin/python ] || python3 -m venv /opt/khvenv
	/opt/khvenv/bin/pip install -q -r bench/requirements.txt

deploy:
	bash scripts/setup/06_deploy.sh

e2e:
	cd bench && $(PY) -u run.py e2e

experiments:
	cd bench && $(PY) -u run.py all

grafana:
	bash scripts/record_grafana.sh

report:
	cd bench && $(PY) analyze.py && $(PY) charts.py && $(PY) gifs.py && $(PY) readme.py

verify:
	$(PY) verify_claims.py

test:
	$(MAKE) -j2 test-unit test-controller

test-unit:
	CGO_ENABLED=1 go test -race $$(go list ./... | grep -v internal/controller)

test-controller:
	KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use -p path)" go test ./internal/controller

lint:
	golangci-lint run

generate:
	$(CONTROLLER_GEN) object paths=./api/... crd paths=./api/... output:crd:dir=deploy/crd
	$(PY) scripts/make_dashboard.py

# test/boxes

The acceptance run on two local "machines" (`make boxes`, build tag `boxes`).

- `box.go`: the harness. It builds `yawl-box:<Dockerfile hash>` from `Dockerfile` and starts `box-one` (172.30.0.11), `box-two` (172.30.0.12) and `box-s3` (172.30.0.20:9000) on `yawl-boxes`. It talks to them through the Docker API only (no `os/exec`).
- `box_test.go`: the harness's own tests (`go test -tags boxes -run TestBox ./test/boxes/`).
- `accept_test.go`: `TestBoxes`, one ordered run: install, the installer again, a second box, a move with a database, an update under load, updates to a dead and a crashing release that go back by themselves, and going back one version by hand. A failed run prints each box's containers, update files and journals (panel, update guard, agent).
- `make accept-releases` builds four signed releases: A and B, a dead one (`0.0.3-accept-dead`, a script that exits 1) and a crashing one (`0.0.4-accept-crash`, a script that runs the real build, `yawl-crash-real` next to it, for 15 seconds and exits 1).

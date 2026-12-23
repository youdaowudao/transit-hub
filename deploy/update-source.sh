#!/usr/bin/env bash

set -Eeuo pipefail

PROJECT_DIR='/opt/transithub'
BACKUP_DIR="$PROJECT_DIR/backups"
BACKUP_FILE="$BACKUP_DIR/transithub.dump"
BACKUP_NEXT="$PROJECT_DIR/.transithub.dump.next"
CONTAINER_BACKUP='/tmp/transithub.dump.next'
POSTGRES_CONTAINER='transithub-postgres'
SERVICE='transithub-api.service'
HEALTH_URL='http://127.0.0.1:10621/api/health'
STATE_DIR='/var/lib/transithub'
ROLLBACK_POINT_FILE="$STATE_DIR/rollback-point.json"
VERIFIED_COMMIT_FILE="$STATE_DIR/verified-commit.json"
ATTEMPTED_VERSION_FILE="$STATE_DIR/attempted-version.json"
MIGRATIONS_DIR="$PROJECT_DIR/backend/internal/database/migrations"
BINARY="$PROJECT_DIR/transithub-api"
BINARY_NEXT="$PROJECT_DIR/transithub-api.next"
BINARY_PREVIOUS="$PROJECT_DIR/transithub-api.previous"
DIST_DIR="$PROJECT_DIR/frontend/dist"
DIST_NEXT="$PROJECT_DIR/frontend/dist.next"
DIST_PREVIOUS="$PROJECT_DIR/frontend/dist.previous"
LOCK_FILE='/run/lock/transithub-maintenance.lock'
SYSTEMD_UNIT_DIR='/etc/systemd/system'
MAINTENANCE_SCRIPTS=(
    'update-source.sh'
    'run-source-upgrade.sh'
    'rollback-source.sh'
    'run-source-rollback.sh'
    'run-service-restart.sh'
)
MAINTENANCE_UNITS=(
    'transithub-upgrade.service'
    'transithub-rollback.service'
    'transithub-restart.service'
)

# BEGIN GENERATED CHANSHUI BUILD FUNCTIONS
# Canonical function source. The marked copies in both maintenance scripts are
# generated from this file; installed maintenance scripts never source a helper.
chanshui_pair_root=''
chanshui_pair_stage=''
chanshui_pair_backup=''
chanshui_stage_ready=0
chanshui_stage_created=0
chanshui_backup_created=0
chanshui_bin_backup_ready=0
chanshui_web_backup_ready=0
chanshui_bin_switched=0
chanshui_web_switched=0

chanshui_require_commands() {
    local name
    local missing=()
    for name in "$@"; do
        command -v "$name" >/dev/null 2>&1 || missing+=("$name")
    done
    if (("${#missing[@]}" > 0)); then
        printf '检测构建失败：找不到必需命令：%s。请安装后重新执行整站升级，本次尚未替换检测文件。\n' "${missing[*]}" >&2
        return 69
    fi
}

chanshui_acquire_build_lock() {
    local root="$1"
    chanshui_require_commands flock || return $?
    mkdir -p "$root/.cache"
    if ! exec 8>"$root/.cache/chanshui-build.lock"; then
        printf '检测构建失败：无法打开项目内构建锁，请检查.cache目录权限。\n' >&2
        return 73
    fi
    if ! flock -n 8; then
        printf '另一项整站构建或升级正在处理检测文件，本次未替换检测产物，请等待完成后重试。\n' >&2
        return 75
    fi
}

# Only exact generated-artifact locations are removable. No data directory is
# accepted, including when restoring a pair which did not exist beforehand.
chanshui_remove_artifact() {
    python3 - "$1" "$2" <<'PY'
from pathlib import Path
import shutil, sys
root = Path(sys.argv[1]).absolute()
target = Path(sys.argv[2]).absolute()
allowed = {
    root / 'chanshui/.artifacts/build.next',
    root / 'chanshui/.artifacts/build.previous',
    root / 'chanshui/.artifacts/build.committed',
    root / 'chanshui/.artifacts/bin/transithub-chanshui',
    root / 'chanshui/web/out-build',
    root / 'chanshui/web/out',
}
if target not in allowed:
    raise SystemExit('拒绝清理非本次检测产物路径：' + str(target))
if target.is_symlink() or target.is_file():
    target.unlink()
elif target.exists():
    shutil.rmtree(target)
PY
}

chanshui_build_stage() {
    local root="$1" stage="$2"
    chanshui_pair_root="$root"
    chanshui_pair_stage="$stage"
    chanshui_pair_backup="$root/chanshui/.artifacts/build.previous"
    chanshui_stage_ready=0
    chanshui_stage_created=0
    chanshui_backup_created=0
    chanshui_bin_backup_ready=0
    chanshui_web_backup_ready=0
    chanshui_bin_switched=0
    chanshui_web_switched=0
    if [[ ! -f "$root/chanshui/cmd/transit-hub/main.go" ]]; then
        printf '目标版本没有模型检测源码，保留已有检测文件和报告，不执行检测构建。\n'
        return 0
    fi
    chanshui_require_commands go node npm python3 || return $?
    if [[ "$stage" != "$root/chanshui/.artifacts/build.next" ]]; then
        printf '检测构建失败：暂存路径不符合固定项目路径，尚未替换检测文件。\n' >&2
        return 65
    fi
    if [[ -e "$chanshui_pair_backup" || -L "$chanshui_pair_backup" ]]; then
        # 构建锁保证此刻没有其他构建在用这份备份，它只可能来自上次替换途中被强行中断。
        # 先把旧文件换回原处再继续；换不回来就停止，备份既不覆盖也不丢弃。
        printf '上次替换检测文件时被中断，正在恢复当时的旧文件。\n'
        chanshui_backup_created=1
        if [[ -e "$chanshui_pair_backup/transithub-chanshui" || -L "$chanshui_pair_backup/transithub-chanshui" ]]; then
            chanshui_bin_backup_ready=1
            chanshui_bin_switched=1
        fi
        if [[ -e "$chanshui_pair_backup/web" || -L "$chanshui_pair_backup/web" ]]; then
            chanshui_web_backup_ready=1
            chanshui_web_switched=1
        fi
        chanshui_restore_pair || return 65
    fi
    chanshui_stage_created=1
    chanshui_remove_artifact "$root" "$stage"
    mkdir -p "$stage" "$root/chanshui/.artifacts/go-tmp" "$root/.cache/npm"
    export GOTOOLCHAIN=local
    export GOCACHE="${GOCACHE:-$root/backend/.cache/go-build}"
    export GOMODCACHE="${GOMODCACHE:-$root/backend/.cache/go-mod}"
    export GOPATH="${GOPATH:-$root/backend/.cache/gopath}"
    export GOTMPDIR="${GOTMPDIR:-$root/chanshui/.artifacts/go-tmp}"
    export TMPDIR="${TMPDIR:-$root/chanshui/.artifacts/go-tmp}"
    export npm_config_cache="${npm_config_cache:-$root/.cache/npm}"
    export NEXT_PUBLIC_TRANSITHUB=1
    export NEXT_TELEMETRY_DISABLED=1
    mkdir -p "$GOCACHE" "$GOMODCACHE" "$GOPATH" "$GOTMPDIR" "$TMPDIR"
    printf '正在构建模型检测程序（单包并发1），尚未替换检测文件。\n'
    (
        trap - ERR
        cd "$root/chanshui"
        GOMAXPROCS=2 GOPROXY=https://proxy.golang.org,direct CGO_ENABLED=0 go build -p=1 -trimpath -o "$stage/transithub-chanshui" ./cmd/transit-hub
        GOMAXPROCS=2 GOPROXY=https://proxy.golang.org,direct go run -p=1 ./cmd/hub-manifest >"$stage/bank-manifest.json"
    )
    printf '正在构建模型检测静态页面，完成后继续整站构建。\n'
    chanshui_remove_artifact "$root" "$root/chanshui/web/out"
    (
        trap - ERR
        cd "$root/chanshui/web"
        if [[ "${CHANSHUI_SKIP_NPM_CI:-0}" != "1" ]]; then
            npm ci --registry=https://registry.npmjs.org
        fi
        npm run build
    )
    python3 - "$root" "$stage" <<'PY'
from pathlib import Path
import json, shutil, sys
root, stage = map(Path, sys.argv[1:])
source = root / 'chanshui/web/out'
if not (stage / 'transithub-chanshui').is_file() or not (stage / 'transithub-chanshui').stat().st_mode & 0o111:
    raise SystemExit('检测构建失败：暂存中没有可执行的检测程序，未替换现有文件')
if not (source / 'index.html').is_file() or not (source / '_next').is_dir():
    raise SystemExit('检测页面导出不完整，缺少index.html或_next，未替换现有文件')
json.loads((stage / 'bank-manifest.json').read_text())
shutil.copytree(source, stage / 'web')
shutil.copyfile(stage / 'bank-manifest.json', stage / 'web/bank-manifest.json')
PY
    chanshui_stage_ready=1
}

chanshui_publish_pair() {
    if ((chanshui_stage_ready == 0)); then return 0; fi
    local binary="$chanshui_pair_root/chanshui/.artifacts/bin/transithub-chanshui"
    local web="$chanshui_pair_root/chanshui/web/out-build"
    chanshui_backup_created=1
    mkdir -p "$chanshui_pair_backup" "$(dirname "$binary")"
    if [[ -e "$binary" || -L "$binary" ]]; then
        chanshui_bin_backup_ready=1
        mv -f "$binary" "$chanshui_pair_backup/transithub-chanshui"
    fi
    if [[ -e "$web" || -L "$web" ]]; then
        chanshui_web_backup_ready=1
        mv -f "$web" "$chanshui_pair_backup/web"
    fi
    chanshui_bin_switched=1
    mv -f "$chanshui_pair_stage/transithub-chanshui" "$binary"
    chanshui_web_switched=1
    mv -f "$chanshui_pair_stage/web" "$web"
}

chanshui_restore_pair() {
    local failure=0
    local binary="$chanshui_pair_root/chanshui/.artifacts/bin/transithub-chanshui"
    local web="$chanshui_pair_root/chanshui/web/out-build"
    if ((chanshui_bin_switched == 0)) || chanshui_remove_artifact "$chanshui_pair_root" "$binary"; then
        if ((chanshui_bin_backup_ready == 1)) && [[ -e "$chanshui_pair_backup/transithub-chanshui" || -L "$chanshui_pair_backup/transithub-chanshui" ]]; then
            mv -fT "$chanshui_pair_backup/transithub-chanshui" "$binary" || failure=1
        fi
    else
        failure=1
    fi
    if ((chanshui_web_switched == 0)) || chanshui_remove_artifact "$chanshui_pair_root" "$web"; then
        if ((chanshui_web_backup_ready == 1)) && [[ -e "$chanshui_pair_backup/web" || -L "$chanshui_pair_backup/web" ]]; then
            mv -fT "$chanshui_pair_backup/web" "$web" || failure=1
        fi
    else
        failure=1
    fi
    if ((failure != 0)); then
        printf '检测产物恢复失败：请检查%s及稳定产物路径的权限；旧备份已保留，不能重复覆盖。\n' "$chanshui_pair_backup" >&2
        return 1
    fi
    if ((chanshui_backup_created == 1)); then
        chanshui_remove_artifact "$chanshui_pair_root" "$chanshui_pair_backup"
    fi
    chanshui_backup_created=0
    chanshui_bin_backup_ready=0
    chanshui_web_backup_ready=0
    chanshui_bin_switched=0
    chanshui_web_switched=0
}

chanshui_commit_pair() {
    # Once health passed, cleanup failure must never roll back valid files.
    chanshui_bin_backup_ready=0
    chanshui_web_backup_ready=0
    chanshui_bin_switched=0
    chanshui_web_switched=0
    if ((chanshui_backup_created == 1)); then
        chanshui_backup_created=0
        # 先整体改名再删除：删到一半被中断时，残缺的旧文件不会被下次构建当成可恢复的备份。
        local committed="$chanshui_pair_root/chanshui/.artifacts/build.committed"
        chanshui_remove_artifact "$chanshui_pair_root" "$committed"
        mv -fT "$chanshui_pair_backup" "$committed"
        chanshui_remove_artifact "$chanshui_pair_root" "$committed"
    fi
}

chanshui_cleanup_stage() {
    if ((chanshui_stage_created == 1)); then
        chanshui_remove_artifact "$chanshui_pair_root" "$chanshui_pair_stage"
    fi
}
# END GENERATED CHANSHUI BUILD FUNCTIONS

# 升级前的提交、版本和数据库迁移版本，以及本次走到了哪一步。
# 失败时据此决定只退回源码还是连同线上文件一起恢复，见 undo_failed_upgrade。
previous_commit=''
previous_version=''
previous_schema_version=''
source_switched=0
artifacts_touched=0
new_version_started=0
install_verified=0

on_error() {
    local exit_code=$?
    trap - ERR
    trap '' INT TERM HUP
    printf '升级失败（第 %s 行，退出码 %s）：%s\n' "$1" "$exit_code" "$2" >&2
    if [[ "$2" == *systemctl* || "$2" == *curl* || "$2" == *health_response* ]]; then
        print_service_diagnostics
    fi
    undo_failed_upgrade
    exit "$exit_code"
}

print_service_diagnostics() {
    sudo systemctl status "$SERVICE" --no-pager -l >&2 || true
    sudo journalctl -u "$SERVICE" -n 100 --no-pager >&2 || true
}

# 安装没有成功时的统一收尾：新版本已通过健康检查就不动它；线上文件还没换就只退回源码；
# 线上文件已经开始替换则恢复升级前的整套版本。
undo_failed_upgrade() {
    if ((install_verified == 1)); then
        printf '新版本已通过健康检查并正在运行，只有最后的收尾步骤没有完成，因此没有恢复旧版本。\n' >&2
    elif ((artifacts_touched == 1)); then
        restore_previous_version || true
    else
        restore_source_before_artifacts
    fi
}

# 备份和构建都在暂存位置进行，此时失败线上服务和文件都还是旧版，把源码退回原提交，
# 保持「工作树 = 正在运行的版本」。
restore_source_before_artifacts() {
    if ((source_switched == 0)) || [[ -z "$previous_commit" ]]; then
        printf '本次还没有改动代码和线上服务。\n' >&2
        return 0
    fi
    if git -C "$PROJECT_DIR" switch --detach "$previous_commit" >/dev/null 2>&1; then
        printf '已把源码退回升级前的提交 %s，线上服务未受影响，处理完上述问题后可直接重新升级。\n' \
            "$previous_commit" >&2
    else
        printf '源码未能退回升级前的提交 %s，重新升级前请先在服务器执行：git -C %s switch --detach %s\n' \
            "$previous_commit" "$PROJECT_DIR" "$previous_commit" >&2
    fi
}

# 新版本装坏了：换回升级前留存的程序和页面并重启，不重新构建，也不改数据库。
# 新版本启动时可能已经改过数据库结构，旧版本不能在其上运行时与一键回滚一样拒绝恢复。
restore_previous_version() {
    local restore_error='' tier='additive-none' current_schema_version

    # 新版本还没启动过就不可能改过数据库，直接换回旧文件；启动过则先停下它再判定，避免判定
    # 之后它又改动数据库。迁移文件只存在于新提交中，判定必须在退回源码之前完成；新版本停不下来
    # 或读不到数据库时按不能恢复处理。
    if ((new_version_started == 1)); then
        tier='destructive'
        if sudo systemctl stop "$SERVICE" && current_schema_version="$(read_schema_version)"; then
            tier="$(classify_rollback "$previous_schema_version" "$current_schema_version")"
        fi
    fi
    if [[ "$tier" == 'destructive' ]]; then
        # 旧版本不能用时，只有新版本还可能恢复服务，检测程序也与它保持同一版本。
        chanshui_commit_pair || true
        sudo systemctl start "$SERVICE" || true
        printf '没有自动恢复到升级前的版本 %s：数据库结构已改变或无法确认，旧版本可能无法在上面运行，必须人工处理。\n' \
            "$previous_version" >&2
        return 1
    fi

    printf '正在自动恢复到升级前的版本 %s，请稍候。\n' "$previous_version" >&2
    if [[ -d "$DIST_PREVIOUS" ]]; then
        if ! rm -rf "$DIST_DIR" || ! mv -f "$DIST_PREVIOUS" "$DIST_DIR"; then
            restore_error='前端页面恢复失败'
        fi
    fi
    if ! mv -f "$BINARY_PREVIOUS" "$BINARY"; then
        restore_error="${restore_error:+$restore_error；}后端程序恢复失败"
    fi
    if ! chanshui_restore_pair; then
        restore_error="${restore_error:+$restore_error；}模型检测程序和页面恢复失败"
    fi
    if ! git -C "$PROJECT_DIR" switch --detach "$previous_commit" >/dev/null 2>&1; then
        restore_error="${restore_error:+$restore_error；}源码退回提交 $previous_commit 失败"
    fi

    # 新版本反复启动失败会占用 systemd 的启动次数限制，先清零，避免旧版本被一并拒绝启动。
    sudo systemctl reset-failed "$SERVICE" >/dev/null 2>&1 || true
    if ! sudo systemctl restart "$SERVICE"; then
        restore_error="${restore_error:+$restore_error；}服务重启失败"
    elif ! wait_for_health >/dev/null 2>&1; then
        restore_error="${restore_error:+$restore_error；}重启后未通过健康检查"
    fi
    if [[ -n "$restore_error" ]]; then
        printf '自动恢复失败：%s；服务可能不可用，必须人工处理。升级失败原因见上。\n' "$restore_error" >&2
        return 1
    fi
    printf '已自动恢复到升级前的版本 %s，服务已通过健康检查，还原点没有改变。升级失败原因见上。\n' \
        "$previous_version" >&2
}

# systemd 以固定 PATH 拉起升级服务，不会加载登录 shell 里的 nvm 等环境。
# 在写还原点、切换代码之前检查必需命令，缺失时直接退出，代码和数据库都不动。
require_commands() {
    local name
    local missing=()
    for name in "$@"; do
        if ! command -v "$name" >/dev/null 2>&1; then
            missing+=("$name")
        fi
    done
    if ((${#missing[@]} == 0)); then
        return 0
    fi
    printf '升级失败：升级服务找不到以下命令：%s。\n' "${missing[*]}" >&2
    printf '升级服务只在这些目录里找命令：%s（不会加载登录 shell 里的 nvm 等环境）。\n' "$PATH" >&2
    printf '处理办法：把缺少的命令安装到 /usr/bin 或 /usr/local/bin；Node.js 若用 nvm 安装，可用 root 执行 ln -sf "$(command -v node)" /usr/local/bin/node 和 ln -sf "$(command -v npm)" /usr/local/bin/npm。\n' >&2
    printf '本次升级尚未改动代码和数据库，处理后直接重新升级即可。\n' >&2
    exit 69
}

# 把仓库内 deploy/ 下的维护脚本与 systemd 单元同步到仓库外的执行位置。
#
# 必须用「写 .next + mv -f」而非直接 cp/tee 覆盖：本脚本自身与 run-source-upgrade.sh
# 此刻正在运行，而 bash 是按文件偏移流式读取脚本的。原地覆盖会让正在执行的脚本
# 从中途读到新内容并崩溃；mv -f 是原子改名，换的是新 inode，已打开的 fd 继续读
# 旧 inode，运行中的进程不受影响，新内容从下一次执行起生效。
#
# 单元文件仅在内容真正变化时才 daemon-reload，避免每次升级都无谓重载。
sync_maintenance_assets() {
    local source_dir="$PROJECT_DIR/deploy"
    local name src dst units_changed=0

    for name in "${MAINTENANCE_SCRIPTS[@]}"; do
        src="$source_dir/$name"
        dst="$PROJECT_DIR/$name"
        [[ -f "$src" ]] || continue
        sudo cp -f "$src" "$dst.next"
        sudo chmod 0755 "$dst.next"
        sudo mv -f "$dst.next" "$dst"
    done

    for name in "${MAINTENANCE_UNITS[@]}"; do
        src="$source_dir/$name"
        dst="$SYSTEMD_UNIT_DIR/$name"
        [[ -f "$src" ]] || continue
        if sudo cmp -s "$src" "$dst"; then
            continue
        fi
        sudo cp -f "$src" "$dst.next"
        sudo chmod 0644 "$dst.next"
        sudo mv -f "$dst.next" "$dst"
        units_changed=1
    done

    if ((units_changed == 1)); then
        sudo systemctl daemon-reload
    fi
}

prepare_go_environment() {
    export HOME="${HOME:-/root}"
    export GOPATH="${GOPATH:-$HOME/go}"
    export GOMODCACHE="${GOMODCACHE:-$GOPATH/pkg/mod}"
    export GOCACHE="${GOCACHE:-$HOME/.cache/go-build}"
    install -d -m 0755 "$GOPATH" "$GOMODCACHE" "$GOCACHE"
}

wait_for_health() {
    local attempts=60
    local attempt
    local health_response
    for ((attempt = 1; attempt <= attempts; attempt++)); do
        if health_response="$(curl -fsS --max-time 2 "$HEALTH_URL" 2>/dev/null)"; then
            if printf '%s' "$health_response" | grep -Eq '"status"[[:space:]]*:[[:space:]]*"ok"'; then
                printf '%s\n' "$health_response"
                return 0
            fi
        fi
        sleep 1
    done

    printf '升级失败：连续检查 %s 次，健康接口都没有返回 status=ok。\n' "$attempts" >&2
    return 1
}

cleanup() {
    chanshui_cleanup_stage || true
    sudo docker exec "$POSTGRES_CONTAINER" rm -f "$CONTAINER_BACKUP" >/dev/null 2>&1 || true
    sudo rm -f "$BACKUP_NEXT" >/dev/null 2>&1 || true
    sudo rm -rf "$DIST_NEXT" >/dev/null 2>&1 || true
    sudo rm -f "$BINARY_NEXT" >/dev/null 2>&1 || true
}

acquire_maintenance_lock() {
    if ! command -v flock >/dev/null 2>&1; then
        printf '升级失败：服务器缺少 flock 命令。\n' >&2
        exit 127
    fi
    if ! exec 9>"$LOCK_FILE"; then
        printf '升级失败：无法打开维护锁文件。\n' >&2
        exit 73
    fi
    if ! flock -n 9; then
        printf '升级失败：回滚、后台服务重启或其他维护任务正在执行。\n' >&2
        exit 75
    fi
}

# 读取库内已应用的最大迁移版本号，供恢复旧版本和回滚时判定数据库结构是否发生变化；读不到时返回失败。
# schema_migrations.version 是 TEXT，存去掉 .sql 的完整文件名；文件名带零填充的
# 定宽数字前缀，字典序与数值序一致，所以取 MAX 后截出数字前缀即为迁移序号。
read_schema_version() {
    local raw
    raw="$(sudo docker exec "$POSTGRES_CONTAINER" psql \
        --username=postgres \
        --dbname=transithub \
        --no-align --tuples-only --quiet \
        --command="SELECT COALESCE(MAX(version), '000000') FROM schema_migrations;" 2>/dev/null |
        tr -d '[:space:]')" || return 1
    raw="${raw%%_*}"
    [[ "$raw" =~ ^[0-9]+$ ]] || return 1
    printf '%s' "$((10#$raw))"
}

# 判定旧版本能否在当前数据库上运行；函数体与 rollback-source.sh 保持一致，由测试核对。
# A 档 additive-none：库内最大迁移版本等于还原点版本，schema 未变化。
# B 档 additive：新增迁移全部声明为 additive，旧代码可容忍多出来的结构。
# C 档 destructive：存在破坏性迁移或缺少声明，拒绝自动回滚。
classify_rollback() {
    local point_schema="$1"
    local current_schema="$2"

    if ((current_schema == point_schema)); then
        printf 'additive-none'
        return 0
    fi

    # current_schema < point_schema：数据库迁移版本低于还原点，这不应发生——
    # 说明还原点记录来自比当前库更新的部署，直接拒绝，避免旧代码面对未知结构。
    if ((current_schema < point_schema)); then
        printf '回滚受阻：当前库迁移版本 (%s) 低于还原点 (%s)，拒绝执行。\n' \
            "$current_schema" "$point_schema" >&2
        printf 'destructive'
        return 0
    fi

    local file version marker
    local unsafe=()
    local seen=()
    for file in "$MIGRATIONS_DIR"/*.sql; do
        [[ -e "$file" ]] || continue
        version="$(basename "$file")"
        version="${version%%_*}"
        [[ "$version" =~ ^[0-9]+$ ]] || continue
        version=$((10#$version))
        ((version > point_schema && version <= current_schema)) || continue
        seen+=("$version")

        marker="$(sed -n 's/^--[[:space:]]*rollback-safe:[[:space:]]*\([a-z-]*\).*/\1/p' "$file" | head -n 1)"
        if [[ "$marker" != 'additive' ]]; then
            unsafe+=("$(basename "$file")：${marker:-缺少 rollback-safe 声明}")
        fi
    done

    # 库内已应用却找不到对应迁移文件，说明无法判断这些变更的性质，一律按破坏性处理。
    local expected=$((current_schema - point_schema))
    if ((${#seen[@]} != expected)); then
        printf '回滚受阻：区间 (%s, %s] 应有 %s 个迁移文件，实际只找到 %s 个。\n' \
            "$point_schema" "$current_schema" "$expected" "${#seen[@]}" >&2
        printf 'destructive'
        return 0
    fi

    if ((${#unsafe[@]} > 0)); then
        printf '回滚受阻：以下迁移不满足增量式回滚条件。\n' >&2
        printf '  - %s\n' "${unsafe[@]}" >&2
        printf 'destructive'
        return 0
    fi

    printf 'additive'
}

write_json_atomic() {
    local target="$1"
    local payload="$2"
    local next="$target.next"

    printf '%s\n' "$payload" | sudo tee "$next" >/dev/null
    sudo chmod 0644 "$next"
    sudo mv -f "$next" "$target"
}

read_json_string() {
    local file="$1"
    local key="$2"
    sed -n "s/.*\"$key\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" "$file" | head -n 1
}

read_json_number() {
    local file="$1"
    local key="$2"
    sed -n "s/.*\"$key\"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p" "$file" | head -n 1
}

# 只在安装成功后调用：把升级前最后一个通过验证的版本写成还原点；重装同一版本时不变。
# 上次安装没有成功也没能恢复时，升级前的源码并未通过验证，改用已验证记录里的版本。
update_rollback_point() {
    local commit="$previous_commit"
    local version="$previous_version"
    local schema_version="$previous_schema_version"

    if [[ -s "$VERIFIED_COMMIT_FILE" && "$(read_json_string "$VERIFIED_COMMIT_FILE" 'commit')" != "$commit" ]]; then
        commit="$(read_json_string "$VERIFIED_COMMIT_FILE" 'commit')"
        version="$(read_json_string "$VERIFIED_COMMIT_FILE" 'version')"
        schema_version="$(read_json_number "$VERIFIED_COMMIT_FILE" 'schemaVersion')"
    fi
    if [[ -z "$commit" || "$commit" == "$(git -C "$PROJECT_DIR" rev-parse HEAD)" ]]; then
        return 0
    fi
    write_json_atomic "$ROLLBACK_POINT_FILE" "$(
        printf '{"commit":"%s","version":"%s","schemaVersion":%s,"dumpPath":"%s","capturedAt":"%s"}' \
            "$commit" "$version" "${schema_version:-0}" "$BACKUP_FILE" \
            "$(date -u +'%Y-%m-%dT%H:%M:%S.%NZ')"
    )"
}

# 记下这个版本已经装过一次，不论成败：后台自动安装据此不再重复安装同一版本，手动升级不受影响。
record_attempted_version() {
    write_json_atomic "$ATTEMPTED_VERSION_FILE" "$(
        printf '{"version":"%s","attemptedAt":"%s"}' \
            "$(read_app_version "$PROJECT_DIR")" "$(date -u +'%Y-%m-%dT%H:%M:%S.%NZ')"
    )"
}

# 升级通过健康检查后，把新提交标记为已验证点，作为下次回滚的可信目标。
mark_verified_commit() {
    local commit="$1"
    local version="$2"
    local schema_version="$3"

    sudo install -d -m 0755 "$STATE_DIR"
    write_json_atomic "$VERIFIED_COMMIT_FILE" "$(
        printf '{"commit":"%s","version":"%s","schemaVersion":%s,"verifiedAt":"%s"}' \
            "$commit" "$version" "${schema_version:-0}" \
            "$(date -u +'%Y-%m-%dT%H:%M:%S.%NZ')"
    )"
}

read_app_version() {
    local dir="$1"
    sed -n 's/^[[:space:]]*defaultAppVersion[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' \
        "$dir/backend/internal/config/config.go" | head -n 1
}

on_signal() {
    trap - ERR
    trap '' INT TERM HUP
    printf '升级失败：收到 %s 信号，已停止执行。\n' "$1" >&2
    undo_failed_upgrade
    exit "$2"
}

trap 'on_error "$LINENO" "$BASH_COMMAND"' ERR
trap 'on_signal INT 130' INT
trap 'on_signal TERM 143' TERM
trap 'on_signal HUP 129' HUP

acquire_maintenance_lock
# 抢到维护锁之后才登记清理，否则抢锁失败退出时会删掉正在执行的那一次的暂存文件。
trap cleanup EXIT
require_commands git sudo docker curl node npm go python3
chanshui_acquire_build_lock "$PROJECT_DIR"

cd "$PROJECT_DIR"
git fetch origin main

previous_commit="$(git rev-parse HEAD)"
previous_version="$(read_app_version "$PROJECT_DIR")"
if ! previous_schema_version="$(read_schema_version)"; then
    printf '升级失败：无法读取数据库当前迁移版本，装坏后将无法判断能否恢复。本次还没有改动代码和线上服务。\n' >&2
    exit 70
fi

sudo install -d -m 0755 "$STATE_DIR"

source_switched=1
git switch --detach origin/main
record_attempted_version

sudo mkdir -p "$BACKUP_DIR"
sudo docker exec "$POSTGRES_CONTAINER" rm -f "$CONTAINER_BACKUP"
sudo docker exec "$POSTGRES_CONTAINER" pg_dump \
    --username=postgres \
    --dbname=transithub \
    --format=custom \
    --file="$CONTAINER_BACKUP"
sudo rm -f "$BACKUP_NEXT"
sudo docker cp "$POSTGRES_CONTAINER:$CONTAINER_BACKUP" "$BACKUP_NEXT"
sudo test -s "$BACKUP_NEXT"
sudo mv -f "$BACKUP_NEXT" "$BACKUP_FILE"
sudo find "$BACKUP_DIR" -maxdepth 1 -type f -name '*.dump' \
    ! -name 'transithub.dump' ! -name 'transithub.pre-rollback.dump' -delete
sudo docker exec "$POSTGRES_CONTAINER" rm -f "$CONTAINER_BACKUP"

chanshui_build_stage "$PROJECT_DIR" "$PROJECT_DIR/chanshui/.artifacts/build.next"

cd "$PROJECT_DIR/frontend"
npm ci --registry=https://registry.npmjs.org
npm --ignore-scripts run build -- --outDir dist.next --emptyOutDir
test -f "$DIST_NEXT/index.html"

cd "$PROJECT_DIR/backend"
prepare_go_environment
GOPROXY=https://proxy.golang.org,direct CGO_ENABLED=0 go build \
    -o "$BINARY_NEXT" \
    ./cmd/api
test -x "$BINARY_NEXT"

# 全部构建成功后才替换线上文件，并先留一份旧程序和旧页面，新版本起不来时用它们恢复。
rm -rf "$DIST_PREVIOUS"
rm -f "$BINARY_PREVIOUS"
if [[ -x "$BINARY" ]]; then
    cp -p "$BINARY" "$BINARY_PREVIOUS"
fi
artifacts_touched=1
chanshui_publish_pair
if [[ -d "$DIST_DIR" ]]; then
    mv -f "$DIST_DIR" "$DIST_PREVIOUS"
fi
mv -f "$DIST_NEXT" "$DIST_DIR"
mv -f "$BINARY_NEXT" "$BINARY"

sudo systemctl stop "$SERVICE"
if ! sudo systemctl stop transithub-chanshui.slice; then
    slice_state="$(sudo systemctl show --property=LoadState --value transithub-chanshui.slice)"
    if [[ "$slice_state" != not-found ]]; then
        printf '无法停止模型检测程序，未启动新版本；请查看 systemd 日志后处理。\n' >&2
        false
    fi
fi
new_version_started=1
sudo systemctl start "$SERVICE"
sudo systemctl is-active --quiet "$SERVICE"

health_response="$(trap - ERR; wait_for_health)"
printf '%s\n' "$health_response"
install_verified=1
chanshui_commit_pair
rm -rf "$DIST_PREVIOUS"
rm -f "$BINARY_PREVIOUS"

# 先用旧的已验证记录确定还原点，再把新版本标记为已验证。
current_schema_version="$(read_schema_version)"
update_rollback_point
mark_verified_commit \
    "$(git -C "$PROJECT_DIR" rev-parse HEAD)" \
    "$(read_app_version "$PROJECT_DIR")" \
    "$current_schema_version"

# 放在健康检查与已验证点之后：升级中途失败时不应把新版维护脚本留在执行位置，
# 否则回滚要依赖的恰好是这批未经验证的脚本。
sync_maintenance_assets

sudo journalctl -u "$SERVICE" -n 100 --no-pager
printf '升级成功：源码已更新，服务已重启并通过健康检查。\n'

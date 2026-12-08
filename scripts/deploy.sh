#!/bin/bash

init="no"
host="$1"
if [ "$host" == "--init" ]; then
  init="yes"
  host="$2"
fi

config=""
if [ "$init" == "yes" ]; then
  read -r -p "? server configuration (JSON): " v
  if [ "$v" != "" ]; then
    config="$v"
  fi
fi

if [ "$host" == "" ]; then
  read -p "? deploy to (domain or IP): " v
  if [ "$v" != "" ]; then
    host="$v"
  fi
fi

if [ "$host" == "" ]; then
  echo "missing host"
  exit 1
fi

read -p "? host os (default is \"linux\"): " goos
read -p "? host architecture (default is \"amd64\"): " goarch
if [ "$goos" == "" ]; then
  goos="linux"
fi
if [ "$goarch" == "" ]; then
  goarch="amd64"
fi

user="root"
read -p "? login user (default is \"root\"): " v
if [ "$v" != "" ]; then
  user="$v"
fi

sshPort="22"
read -p "? ssh port (default is 22): " v
if [ "$v" != "" ]; then
  sshPort="$v"
fi

echo "--- building(${goos}_$goarch)..."
export GOOS=$goos
export GOARCH=$goarch
version=$(git -C "$(dirname "$0")" describe --tags --always --dirty --exclude 'v*.*.*' 2>/dev/null)
CGO_ENABLED=0 go build -ldflags="-s -w -X 'github.com/esm-dev/esm.sh/server.VERSION=${version:-PROD}'" -o esmd "$(dirname "$0")/../server/esmd/main.go"
if [ "$?" != "0" ]; then
  exit 1
fi
du -h esmd

# [warning] the config may contain secrets and any characters, so it goes to the remote shell as base64
config64=$(printf '%s' "$config" | base64 | tr -d '\n')

echo "--- uploading..."
tar -czf esmd.tar.gz esmd
scp -P $sshPort esmd.tar.gz $user@$host:/tmp/esmd.tar.gz
if [ "$?" != "0" ]; then
  rm -f esmd
  rm -f esmd.tar.gz
  exit 1
fi

echo "--- installing..."
ssh -p $sshPort ${user}@${host} << EOF
  # keep going if the ssh connection drops, so the deploy finishes or rolls back
  trap '' HUP PIPE
  cd /tmp
  rm -f esmd
  tar -xzf esmd.tar.gz
  chmod +x esmd
  if [ "\$?" != "0" ]; then
    exit 1
  fi
  rm -f esmd.tar.gz

  git version
  if [ "\$?" == "127" ]; then
    apt-get update
    apt-get install -y git
  fi

  configjson=/etc/esmd/config.json
  servicerc=/etc/systemd/system/esmd.service
  cronrc=/etc/cron.monthly/esmd
  bin=/usr/local/bin/esmd

  # the old monthly cron job deletes the npm store under the running server
  if [ -f \$cronrc ]; then
    if printf '#!/bin/bash\n# purge npm cache\nmv /esm/npm /tmp/_npm\nrm -rf /tmp/_npm\n' | cmp -s - \$cronrc; then
      rm -f \$cronrc
      echo "Removed the old npm purge cron job \$cronrc."
    else
      echo "Notice: remove \$cronrc if it purges /esm/npm, the server purges idle npm packages itself."
    fi
  fi

  rm -f \$configjson.tmp \$configjson.prev \$bin.prev
  if [ -f \$bin ]; then
    cp -p \$bin \$bin.prev || exit 1
  fi

  rollback() {
    echo "Deploy failed, rolling back..."
    rm -f \$configjson.tmp
    if [ -f \$configjson.prev ]; then
      mv -f \$configjson.prev \$configjson
    fi
    if [ -f \$bin.prev ]; then
      mv -f \$bin.prev \$bin
      systemctl restart esmd.service
    fi
    exit 1
  }
  trap '[ "\$deployed" == "yes" ] || rollback' EXIT

  if [ "$init" == "yes" ]; then
    addgroup esm
    adduser --ingroup esm --home=/esm --disabled-login --disabled-password --gecos "" esm
    if [ "$config64" != "" ]; then
      mkdir -p /etc/esmd
      (umask 077 && echo '$config64' | base64 -d > \$configjson.tmp) || exit 1
      chgrp esm \$configjson.tmp && chmod 640 \$configjson.tmp || exit 1
      if [ -f \$configjson ]; then
        cp -p \$configjson \$configjson.prev || exit 1
      fi
      mv -f \$configjson.tmp \$configjson || exit 1
    fi
    rm -f \$servicerc
    echo "[Unit]" >> \$servicerc
    echo "Description=esm.sh service" >> \$servicerc
    echo "After=network.target" >> \$servicerc
    echo "StartLimitIntervalSec=0" >> \$servicerc
    echo "[Service]" >> \$servicerc
    echo "Type=simple" >> \$servicerc
    if [ -f \$configjson ]; then
      echo "ExecStart=/usr/local/bin/esmd --config=\$configjson" >> \$servicerc
    else
      echo "ExecStart=/usr/local/bin/esmd" >> \$servicerc
    fi
    echo "WorkingDirectory=/esm" >> \$servicerc
    echo "Group=esm" >> \$servicerc
    echo "User=esm" >> \$servicerc
    echo "AmbientCapabilities=CAP_NET_BIND_SERVICE" >> \$servicerc
    echo "Restart=always" >> \$servicerc
    echo "RestartSec=5" >> \$servicerc
    echo "Environment=\"ESMDIR=/esm\"" >> \$servicerc
    echo "[Install]" >> \$servicerc
    echo "WantedBy=multi-user.target" >> \$servicerc
  else
    systemctl stop esmd.service || exit 1
    echo "Stopped esmd.service."
  fi

  mv -f esmd \$bin || exit 1

  if [ -d /esm/npm ]; then
    mv -T /esm/npm /esm/_npm.\$(date +%s)
  fi
  nohup rm -rf /esm/_npm.* </dev/null >/dev/null 2>&1 &

  if [ "$init" == "yes" ]; then
    systemctl daemon-reload
    systemctl enable esmd.service
  fi

  # restart, not start: on a second --init the old server is still running
  systemctl restart esmd.service || exit 1
  echo "Started esmd.service."

  # Type=simple units are "started" even if the binary crashes, so wait for 3 good checks in a row
  port=\$(grep -v '^[[:space:]]*//' \$configjson 2>/dev/null | grep -o '"port"[[:space:]]*:[[:space:]]*[0-9]*' | head -1 | grep -o '[0-9]*\$')
  passed=0
  for i in \$(seq 60); do
    sleep 2
    if systemctl is-active --quiet esmd.service && { ! command -v curl >/dev/null || curl -fs -o /dev/null --max-time 5 "http://localhost:\${port:-80}/status.json"; }; then
      passed=\$((passed + 1))
      if [ \$passed -ge 3 ]; then
        break
      fi
    else
      passed=0
    fi
  done
  if [ \$passed -lt 3 ]; then
    echo "esmd.service is not healthy."
    exit 1
  fi
  deployed=yes
  rm -f \$configjson.prev
  echo "esmd.service is healthy."
EOF
status=$?

rm -f esmd
rm -f esmd.tar.gz
exit $status

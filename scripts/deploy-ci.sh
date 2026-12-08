#!/bin/bash

mkdir -p ~/.ssh
echo "${DEPLOY_SSH_PRIVATE_KEY}" >> ~/.ssh/id_ed25519
chmod 600 ~/.ssh/id_ed25519
ssh-keyscan -p "$DEPLOY_SSH_PORT" "$DEPLOY_HOST" >> ~/.ssh/known_hosts
echo "Host esm.sh" >> ~/.ssh/config
echo "  HostName ${DEPLOY_HOST}" >> ~/.ssh/config
echo "  Port ${DEPLOY_SSH_PORT}" >> ~/.ssh/config
echo "  User ${DEPLOY_SSH_USER}" >> ~/.ssh/config
echo "  IdentityFile ~/.ssh/id_ed25519" >> ~/.ssh/config
echo "  IdentitiesOnly yes" >> ~/.ssh/config

echo "--- building server..."
CGO_ENABLED=0 go build -ldflags="-s -w -X 'github.com/esm-dev/esm.sh/server.VERSION=${SERVER_VERSION}'" -o esmd "$(dirname "$0")/../server/esmd/main.go"
if [ "$?" != "0" ]; then
  exit 1
fi
du -h esmd

# [warning] the config may contain secrets and any characters, so it goes to the remote shell as base64
config64=$(printf '%s' "$SERVER_CONFIG" | base64 | tr -d '\n')

echo "--- uploading server build..."
tar -czf esmd.tar.gz esmd
scp esmd.tar.gz esm.sh:/tmp/esmd.tar.gz
if [ "$?" != "0" ]; then
  exit 1
fi

echo "--- installing server..."
ssh esm.sh << EOF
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
  reload=no

  if [ ! -f \$servicerc ]; then
    addgroup esm
    adduser --ingroup esm --home /esm --disabled-login --disabled-password --gecos "" esm
    echo "[Unit]" >> \$servicerc
    echo "Description=esm.sh service" >> \$servicerc
    echo "After=network.target" >> \$servicerc
    echo "StartLimitIntervalSec=0" >> \$servicerc
    echo "[Service]" >> \$servicerc
    echo "Type=simple" >> \$servicerc
    echo "ExecStart=/usr/local/bin/esmd --config=\$configjson" >> \$servicerc
    echo "WorkingDirectory=/esm" >> \$servicerc
    echo "Group=esm" >> \$servicerc
    echo "User=esm" >> \$servicerc
    echo "AmbientCapabilities=CAP_NET_BIND_SERVICE" >> \$servicerc
    echo "Restart=always" >> \$servicerc
    echo "RestartSec=5" >> \$servicerc
    echo "Environment=\"ESMDIR=/esm\"" >> \$servicerc
    echo "[Install]" >> \$servicerc
    echo "WantedBy=multi-user.target" >> \$servicerc
    reload=yes
  fi

  # the old monthly cron job of deploy.sh deletes the npm store under the running server
  if [ -f \$cronrc ]; then
    if printf '#!/bin/bash\n# purge npm cache\nmv /esm/npm /tmp/_npm\nrm -rf /tmp/_npm\n' | cmp -s - \$cronrc; then
      rm -f \$cronrc
      echo "Removed the old npm purge cron job \$cronrc."
    else
      echo "Notice: remove \$cronrc if it purges /esm/npm, the server purges idle npm packages itself."
    fi
  fi

  # an empty SERVER_CONFIG keeps the current config
  mkdir -p /etc/esmd
  rm -f \$configjson.tmp \$configjson.prev \$bin.prev
  if [ "$config64" != "" ]; then
    (umask 077 && echo '$config64' | base64 -d > \$configjson.tmp) || exit 1
  elif [ ! -f \$configjson ]; then
    echo "{}" > \$configjson.tmp
  fi
  if [ -f \$configjson.tmp ]; then
    chgrp esm \$configjson.tmp && chmod 640 \$configjson.tmp || exit 1
    if [ -f \$configjson ]; then
      cp -p \$configjson \$configjson.prev || exit 1
    fi
  fi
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

  if [ "\$reload" == "no" ]; then
    systemctl stop esmd.service || exit 1
    echo "Stopped esmd.service."
  fi

  if [ -f \$configjson.tmp ]; then
    mv -f \$configjson.tmp \$configjson || exit 1
  fi
  mv -f esmd \$bin || exit 1

  if [ -d /esm/npm ]; then
    mv -T /esm/npm /esm/_npm.\$(date +%s)
  fi
  nohup rm -rf /esm/_npm.* </dev/null >/dev/null 2>&1 &

  if [ "\$reload" == "yes" ]; then
    systemctl daemon-reload
    systemctl enable esmd.service
  fi

  systemctl start esmd.service || exit 1
  echo "Started esmd.service."

  # Type=simple units are "started" even if the binary crashes, so wait for 3 good checks in a row
  port=\$(grep -v '^[[:space:]]*//' \$configjson | grep -o '"port"[[:space:]]*:[[:space:]]*[0-9]*' | head -1 | grep -o '[0-9]*\$')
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
if [ "$?" != "0" ]; then
  exit 1
fi

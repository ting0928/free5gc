#!/bin/bash
# 停掉 umc-run 的 free5GC、iperf3，並清掉 free-ran-ue 的 namespace
sudo pkill -f "\./bin/(nrf|amf|smf|udr|pcf|udm|nssf|ausf|chf|nef|upf)"
sudo pkill -9 iperf3 2>/dev/null
(cd ~/free-ran-ue && make ns-down >/dev/null 2>&1)
sleep 3
pgrep -fa "\./bin/" || echo "free5GC 都停了，namespace 已清除"

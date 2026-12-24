# Network runbook

Addresses here are examples from the documentation range.

## Overview
| Name | Role | Address |
| --- | --- | --- |
| heron | file server | 192.0.2.10 |
| curlew | backup server | 192.0.2.11 |
| plover | print server | 192.0.2.12 |
| dunlin | shop floor gateway | 192.0.2.20 |

## Backups
curlew pulls from heron every night at 01:15. Daily copies are kept for 30 days, monthly ones for 24 months. Once a quarter somebody restores one folder as a test and writes the result into the log.

## heron is full
1. Look at `/srv/share/_scans`: it grows fastest. Scans older than 90 days can go.
2. If that is not enough, extend the volume: `lvextend -L +200G /dev/vg0/share && resize2fs /dev/vg0/share`.
3. Tell the design team; their render cache is the next largest.

## Printer on the shop floor prints nothing
Restart the spooler on plover, not the printer: `systemctl restart cups`. If the queue is stuck, clear it with `cancel -a zebra-2`.

## Guest wifi
The password changes on the first Monday of each month. Reception has it on the card behind the desk. Guests get no access to the 192.0.2.0/24 network.

## Who may log in
Tomasz and Nadia have administrator accounts. Everybody else asks for access through the help desk; it is granted for eight hours at a time.

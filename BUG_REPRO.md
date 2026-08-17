# Bug Reproduction

## 包的性质

当前 test_model_fix 保存的是被测模型修复后的结果源码，不是初始含 Bug 源码。要复现原始缺陷，必须检出下面固定的 parent SHA；不要在当前修复结果源码上期待重新出现修复前失败。生成系统使用的可信验证补丁和完整验证日志仅在本地留存，不提交到结果分支。

## 问题现象

出了一起放行事故：一票动力电池在温度还超标的情况下被目的港报关直接放掉了，系统一路都没有拦。

过程是这样。电池柜 C-BAT-1 在 H1-03，传感器 SN-1 阈值 5–15 ℃。第一次温度飘到 20 ℃，报警正常开出来（level 3，符合电池货规定）：

```
$ curl -sS -X POST localhost:51551/sensors/SN-1/reading -d '{"monitor_id":"mon-1","value":20}'
{"alarm":{"id":"9ea48261f65e8f8d","cargo_id":"C-BAT-1","slot_id":"H1-03","level":3,"status":"open",...},"created":true}
http_code=200
```

监控员 30 分钟内响应、处置完毕，按流程签收并关闭：

```
$ curl -sS -X POST localhost:51551/alarms/9ea48261f65e8f8d/ack -d '{"responder_id":"mon-1"}'
{"status":"acknowledged"}
$ curl -sS -X POST localhost:51551/alarms/9ea48261f65e8f8d/resolve
{"status":"resolved"}
http_code=200
```

过了几个小时，同一个柜子又飘出去了，18 ℃：

```
$ curl -sS -X POST localhost:51551/sensors/SN-1/reading -d '{"monitor_id":"mon-1","value":18}'
{"alarm":{"id":"9ea48261f65e8f8d","cargo_id":"C-BAT-1","slot_id":"H1-03","level":3,"status":"resolved","triggered_at":"2026-08-17T13:23:08.757243+08:00","acked_by":"mon-1",...},"created":false}
http_code=200
```

created 是 false，回给我的还是几个小时前那条已经 resolved 的旧报警——新的这次越界没有开出任何报警，监控员那边什么都没看到。再报一条 21 ℃，还是一样：

```
$ curl -sS -X POST localhost:51551/sensors/SN-1/reading -d '{"monitor_id":"mon-1","value":21}'
{"alarm":{"id":"9ea48261f65e8f8d",...,"status":"resolved",...},"created":false}
http_code=200
```

于是到了目的港，报关校验认为这票货没有未处理的报警，直接放行：

```
$ curl -sS -X POST localhost:51551/customs/C-BAT-1/clear -d '{"specialist_id":"customs-1"}'
{"id":"C-BAT-1","owner_id":"owner-north","type":"power_battery",...,"status":"cleared",...}
http_code=200
$ curl -sS localhost:51551/cargo/C-BAT-1
{"id":"C-BAT-1",...,"status":"cleared",...}
http_code=200
```

货其实还在 21 ℃ 上，温度记录里也明明白白写着，但状态已经是 cleared 了。

第一次越界是好的，同一次越界期间反复上报也确实不该重复开报警（这个去重我们是要的）。坏的是「上一次报警已经处置关闭之后，又来一次新的越界」这种情况——一票货在整个 20 天航程里只会有一次报警机会，之后再怎么超标都是静默的。

帮我修掉：上一次报警被签收或关闭之后，再次温度越界必须重新开出一条新的报警（电池货仍是 level 3、状态 open、30 分钟响应时限重新计时），并且在它被处置完之前继续拦住目的港报关；同一次越界期间的重复上报仍然不许重复开报警。已有测试跑一遍不要有回归。

## 含 Bug 版本

- 仓库：11DingKing/go-a1047b-t018-05
- 仓库地址：https://github.com/11DingKing/go-a1047b-t018-05.git
- parent SHA：f8956230248da20f7250da0b03f964a7bfc57533

## 复现步骤

```bash
git clone -- https://github.com/11DingKing/go-a1047b-t018-05.git bug-repro
cd bug-repro
git checkout --detach f8956230248da20f7250da0b03f964a7bfc57533
go test ./internal/service/ ./internal/transport/ -run "TestSecondDeviationAfterResolutionOpensANewAlarm|TestSecondDeviationBlocksCustomsClearance|TestDeviationAfterAcknowledgementOpensANewAlarm|TestRepeatBreachWhileAlarmOpenStaysIdempotent|TestRepeatBreachWhileAlarmEscalatedStaysIdempotent|TestHTTPSecondExcursionOpensANewAlarm|TestHTTPCustomsBlockedByAnUnresolvedSecondExcursion|TestHTTPCustomsClearsAfterEveryExcursionIsResolved" -count=1 -timeout=120s
```

## 双架构完整错误信息

### linux/amd64

- 容器内复现预期退出码：1
- 容器内复现实际退出码：1

stdout：

```text
$ go test ./internal/service/ ./internal/transport/ -run "TestSecondDeviationAfterResolutionOpensANewAlarm|TestSecondDeviationBlocksCustomsClearance|TestDeviationAfterAcknowledgementOpensANewAlarm|TestRepeatBreachWhileAlarmOpenStaysIdempotent|TestRepeatBreachWhileAlarmEscalatedStaysIdempotent|TestHTTPSecondExcursionOpensANewAlarm|TestHTTPCustomsBlockedByAnUnresolvedSecondExcursion|TestHTTPCustomsClearsAfterEveryExcursionIsResolved" -count=1 -timeout=120s
--- FAIL: TestSecondDeviationAfterResolutionOpensANewAlarm (0.01s)
    repeat_deviation_test.go:53: second deviation opened no alarm; caller was handed alarm id-1 in status resolved
--- FAIL: TestSecondDeviationBlocksCustomsClearance (0.00s)
    repeat_deviation_test.go:90: customs clearance must be blocked while a new excursion is unresolved
--- FAIL: TestDeviationAfterAcknowledgementOpensANewAlarm (0.00s)
    repeat_deviation_test.go:112: deviation after acknowledgement did not open a new alarm (created=false id=id-1)
FAIL
FAIL	arcticcargoserver/internal/service	0.089s
--- FAIL: TestHTTPSecondExcursionOpensANewAlarm (0.05s)
    repeat_deviation_test.go:67: second excursion reported created=false and handed back alarm alm-1
--- FAIL: TestHTTPCustomsBlockedByAnUnresolvedSecondExcursion (0.00s)
    repeat_deviation_test.go:86: customs clearance returned status 200, want 409 while a new excursion is unresolved; body map[declared_at:2026-08-17T07:07:57.335062537Z id:c1 insurance_value:1000 owner_id:owner1 requested_range:map[max:14 min:6] status:cleared type:power_battery]
--- FAIL: TestHTTPCustomsClearsAfterEveryExcursionIsResolved (0.00s)
    repeat_deviation_test.go:97: second excursion opened no alarm (handed back alm-1)
FAIL
FAIL	arcticcargoserver/internal/transport	0.110s
FAIL

```

stderr：

```text
(empty)
```

### linux/arm64

- 容器内复现预期退出码：1
- 容器内复现实际退出码：1

stdout：

```text
$ go test ./internal/service/ ./internal/transport/ -run "TestSecondDeviationAfterResolutionOpensANewAlarm|TestSecondDeviationBlocksCustomsClearance|TestDeviationAfterAcknowledgementOpensANewAlarm|TestRepeatBreachWhileAlarmOpenStaysIdempotent|TestRepeatBreachWhileAlarmEscalatedStaysIdempotent|TestHTTPSecondExcursionOpensANewAlarm|TestHTTPCustomsBlockedByAnUnresolvedSecondExcursion|TestHTTPCustomsClearsAfterEveryExcursionIsResolved" -count=1 -timeout=120s
--- FAIL: TestSecondDeviationAfterResolutionOpensANewAlarm (0.00s)
    repeat_deviation_test.go:53: second deviation opened no alarm; caller was handed alarm id-1 in status resolved
--- FAIL: TestSecondDeviationBlocksCustomsClearance (0.00s)
    repeat_deviation_test.go:90: customs clearance must be blocked while a new excursion is unresolved
--- FAIL: TestDeviationAfterAcknowledgementOpensANewAlarm (0.00s)
    repeat_deviation_test.go:112: deviation after acknowledgement did not open a new alarm (created=false id=id-1)
FAIL
FAIL	arcticcargoserver/internal/service	0.006s
--- FAIL: TestHTTPSecondExcursionOpensANewAlarm (0.00s)
    repeat_deviation_test.go:67: second excursion reported created=false and handed back alarm alm-1
--- FAIL: TestHTTPCustomsBlockedByAnUnresolvedSecondExcursion (0.00s)
    repeat_deviation_test.go:86: customs clearance returned status 200, want 409 while a new excursion is unresolved; body map[declared_at:2026-08-17T07:08:38.726586478Z id:c1 insurance_value:1000 owner_id:owner1 requested_range:map[max:14 min:6] status:cleared type:power_battery]
--- FAIL: TestHTTPCustomsClearsAfterEveryExcursionIsResolved (0.00s)
    repeat_deviation_test.go:97: second excursion opened no alarm (handed back alm-1)
FAIL
FAIL	arcticcargoserver/internal/transport	0.010s
FAIL

```

stderr：

```text
(empty)
```

## 通过条件

定向测试与全量回归在 linux/amd64、linux/arm64 双架构下均通过。
上一条报警已被 resolve 之后再次温度越界：created=true，返回的是一条新 id、状态 open 的报警，电池货 level 仍为 3，报警台账条数增加。
上一条报警只被 ack、尚未 resolve 时再次温度越界：同样开出新的报警。
同一次越界期间的重复上报仍然是幂等的：created=false 且回带那条仍未处置的报警，报警台账不新增。
报警已被自动升级（escalated）时的重复上报同样不新增报警。
存在未处置的新报警时，目的港报关必须返回 409 被拦住；把每一次越界都处置完毕后报关才放行。
不得放宽或删除既有断言，不得改测试来迁就实现。

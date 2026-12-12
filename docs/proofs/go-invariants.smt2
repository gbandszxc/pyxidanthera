; 逐项寻找反例。所有大整数均使用十进制，显式检查 Go 容器的上下界。
(set-logic QF_LIA)
(define-fun u32 () Int 4294967295)
(define-fun u64 () Int 18446744073709551615)
(define-fun in32 ((v Int)) Bool (and (<= 0 v) (<= v u32)))

; 1. 整数估算与截取判据等价。q 的范围包含整个 8 MiB 输入，按每字节最多 4 计。
(declare-const q Int)
(declare-const limit Int)
(define-fun token-error () Bool
  (and (<= 0 q) (<= q (* 4 8388608)) (in32 limit)
       (or (> (+ (* 11 q) 39) u64) (> (* 40 limit) u64)
           (> (div (+ (* 11 q) 39) 40) u32)
           (xor (<= (div (+ (* 11 q) 39) 40) limit)
                (<= q (div (* 40 limit) 11))))))

; 2. 调用预算在整个 uint32 域中单调，且不会落入 0 所表示的无限制分支。
(declare-const n Int)
(declare-const m Int)
(define-fun raw ((v Int)) Int (+ 64 (* 32 v)))
(define-fun budget ((v Int)) Int (ite (> (raw v) u32) u32 (raw v)))
(define-fun budget-error () Bool
  (and (in32 n) (in32 m) (<= n m)
       (or (> (raw m) u64) (< (budget n) 64)
           (> (budget n) (budget m)) (> (budget m) u32))))

; 3. 两次饱和减法给出最大可用输入，输入为零也放不下时返回零。
(declare-const window Int)
(declare-const output Int)
(define-fun sub ((a Int) (b Int)) Int (ite (>= a b) (- a b) 0))
(define-fun available () Int (sub (sub window output) 256))
(define-fun fits ((a Int)) Bool (<= (+ a output 256) window))
(define-fun window-error () Bool
  (and (in32 window) (in32 output)
       (or (not (in32 available)) (and (> available 0) (not (fits available)))
           (fits (+ 1 available)) (> (+ available output 256) u64))))

; 4. 对未跳过块，验证判定与待办分区。裁决 0=pass，1=needs_fix，其余未知。
(declare-const draft Bool)
(declare-const current Bool)
(declare-const repair Bool)
(declare-const blocking Bool)
(declare-const verdict Int)
(define-fun rework () Bool
  (and draft (or repair (and current (or blocking (= verdict 1))))))
(define-fun passed () Bool
  (and draft current (= verdict 0) (not rework)))
(define-fun reviewing () Bool (and draft (not rework) (not passed)))
(define-fun gate-error () Bool
  (or (not (= 1 (+ (ite draft 0 1) (ite rework 1 0) (ite passed 1 0) (ite reviewing 1 0))))
      (and passed (or (not draft) (not current) repair blocking (distinct verdict 0)))))

; 5. 暂停、恢复、取消、完成以及无操作的归纳基与归纳步。观察点在任务锁外。
(declare-const paused Bool)
(declare-const cancelled Bool)
(declare-const finished Bool)
(declare-const op Int)
(define-fun safe ((p Bool) (c Bool) (f Bool)) Bool (not (and p (or c f))))
(define-fun p1 () Bool (ite (= op 0) (and (not cancelled) (not finished))
                        (ite (or (= op 1) (= op 2) (= op 3)) false paused)))
(define-fun c1 () Bool (or cancelled (= op 2)))
(define-fun f1 () Bool (or finished (= op 3)))
(define-fun control-error () Bool
  (or (not (safe false false false))
      (and (safe paused cancelled finished)
           (or (not (safe p1 c1 f1)) (and cancelled (not c1)) (and finished (not f1))))))

; 6. 版本重置的任一槽。成功要求所有下游槽仍有余量，失败保持原值。
(declare-const old Int)
(declare-const slot Int)
(declare-const start Int)
(declare-const success Bool)
(define-fun downstream () Bool (>= slot start))
(define-fun result () Int (ite (and success downstream) (+ old 1) old))
(define-fun version-error () Bool
  (and (<= 1 old) (<= old u64) (<= 0 slot) (< slot 5) (<= 0 start) (< start 5)
       (=> (and success downstream) (< old u64))
       (or (> result u64) (< result 1)
           (and success downstream (<= result old))
           (and (or (not success) (not downstream)) (distinct result old)))))

; 7. 每个分片在回退到 UTF-8 起始字节后仍有进展。合法码点宽度最多 4。
(declare-const bytes Int)
(declare-const cap Int)
(declare-const back Int)
(define-fun cut () Int (- cap back))
(define-fun shard-error () Bool
  (and (> bytes cap) (>= cap 4) (<= 0 back) (<= back 3)
       (or (<= cut 0) (> cut cap) (>= (- bytes cut) bytes) (< (- bytes cut) 1))))

; 8. 固定正基础额度，已用次数直接恢复。两次手动追加交换顺序不会改变余额。
(declare-const base Int)
(declare-const used Int)
(declare-const extra Int)
(declare-const grant1 Int)
(declare-const grant2 Int)
(define-fun add32 ((a Int) (b Int)) Int (ite (> (+ a b) u32) u32 (+ a b)))
(define-fun balance ((amount Int)) Int (sub (add32 base amount) used))
(define-fun after1 () Int (add32 extra grant1))
(define-fun after2 () Int (add32 after1 grant2))
(define-fun grant-error () Bool
  (and (in32 base) (> base 0) (in32 used) (in32 extra)
       (<= 1 grant1) (<= grant1 10000) (<= 1 grant2) (<= grant2 10000)
       (or (not (in32 (balance after2)))
           (distinct after2 (add32 (add32 extra grant2) grant1))
           (< (balance after1) (balance extra))
           (> (- (balance after1) (balance extra)) grant1)
           (and (>= used (+ base extra)) (> (balance extra) 0))
           (and (> (balance extra) 0) (distinct (+ used (balance extra)) (add32 base extra))))))

(assert (or token-error budget-error window-error gate-error control-error version-error shard-error grant-error))
(check-sat)

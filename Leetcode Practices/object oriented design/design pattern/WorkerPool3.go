/*
## 协程即队列（Goroutine-as-Queue）

**目的**：控制同时执行的任务数量，保护下游（数据库、外部接口、CPU），同时允许有限排队；提交方非阻塞，满了就快速拒绝。

**它不节省资源**：每个排队任务占一个协程。它用一点协程内存，换掉了自己维护队列的复杂度。

### 结构

| 组件 | 容量 | 作用 |
|---|---|---|
| 有界协程池 | 排队 + 执行的总数 | 保护自己：限制总量，满了就拒绝 |
| 信号量 | 最大并发数 | 保护下游：限制同时执行的数量 |
| 阻塞在信号量上的协程 | — | 就是队列本身 |

### 优点

- 代码极少
- 每个任务有专属协程等待，不存在"谁来消费"的问题，没有唤醒丢失的竞态
- 优雅关闭由池自带

### 代价

- **内存**：每个排队任务一个协程（2–8 KB），显式队列里只需几十字节。任务携带的数据较大时，这个差距可以忽略
- **顺序**：近似 FIFO，不严格
- **撤销**：排队中的任务不能撤销，除非等待信号量时 `select` 一个 `ctx.Done()`
- **容量语义**：真正的排队空间是 `cap - max`

### 何时用

- **适用**：排队量在几千以内，追求简洁
- **不适用**：排队量巨大且任务很轻、需要严格顺序、吞吐极高。这时改用"锁 + 显式队列 + 按需 worker"

### 背后的原则

1. Go 的协程很便宜，可以用协程的内存去换掉自己管理状态的复杂度
2. 如果必须自己管理状态，就把需要保持一致的多份状态放在同一把锁下，不要用原子操作加二次检查去绕
*/
package main

import "time"

type Queue struct {
	pool *ants.Pool
	sem  chan struct{}
}

// max：最大并发数；cap：排队和执行中的任务总数上限
func New(max, cap int) (*Queue, error) {
	pool, err := ants.NewPool(cap, ants.WithNonblocking(true))
	if err != nil {
		return nil, err
	}
	return &Queue{pool: pool, sem: make(chan struct{}, max)}, nil
}

// Submit 非阻塞；容量满时返回 ants.ErrPoolOverload。
func (q *Queue) Submit(task func()) error {
	return q.pool.Submit(func() {
		q.sem <- struct{}{}
		defer func() { <-q.sem }()
		task()
	})
}

// Close 不再接收新任务，等待排队和执行中的任务完成。
func (q *Queue) Close(timeout time.Duration) error {
	return q.pool.ReleaseTimeout(timeout)
}

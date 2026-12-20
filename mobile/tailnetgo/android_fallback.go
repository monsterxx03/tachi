//go:build android

package tailnetgo

// Android 的 SELinux 不让普通 App 绑 netlink_route 套接字（Android 16 / 小米实测：
// avc denied { bind } tclass=netlink_route_socket），而 Go 的 net.Interfaces 在
// GOOS=android 下正是走 netlink，于是 tsnet 启动时报
// "route ip+net: netlinkrib: permission denied"。
//
// tailscale 自带的 androidbin 包就是为这个准备的兜底：net.Interfaces 失败时（且没人用
// Java 注册过 getter）退回到一块合成网卡，地址靠“让内核给出站路由挑一个源地址”得到。
// 它默认不链进 tsnet，必须这样显式 blank import；在普通 Linux 上什么也不做。
import _ "tailscale.com/feature/androidbin"

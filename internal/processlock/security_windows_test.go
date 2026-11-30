//go:build windows

package processlock

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsForeignAndPermissiveRootACL(t *testing.T) {
	for _, kind := range []string{"foreign-owner", "everyone-access"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			root := filepath.Join(home, ".clockoli", "locks")
			if err := ensureLockRoot(root); err != nil {
				t.Fatal(err)
			}
			current, err := windows.GetCurrentProcessToken().GetTokenUser()
			if err != nil {
				t.Fatal(err)
			}
			var sddl string
			if kind == "foreign-owner" {
				sddl = "O:SYD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
			} else {
				sddl = "D:P(A;OICI;FA;;;" + current.User.Sid.String() + ")(A;OICI;FA;;;WD)"
			}
			sd, err := windows.SecurityDescriptorFromString(sddl)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "foreign-owner" {
				owner, _, err := sd.Owner()
				if err != nil {
					t.Fatal(err)
				}
				if err := windows.SetNamedSecurityInfo(root, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, owner, nil, nil, nil); err != nil {
					t.Skipf("cannot change owner without privilege: %v", err)
				}
				t.Cleanup(func() {
					if err := windows.SetNamedSecurityInfo(root, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, current.User.Sid, nil, nil, nil); err != nil {
						t.Errorf("restore directory owner: %v", err)
					}
				})
			} else {
				acl, _, err := sd.DACL()
				if err != nil {
					t.Fatal(err)
				}
				if err := windows.SetNamedSecurityInfo(root, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := ensureLockRoot(root); err == nil {
				t.Fatal("insecure ACL accepted")
			}

		})
	}
}

func TestWindowsCreatedRootHasTokenUserOwner(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".clockoli", "locks")
	if err := ensureLockRoot(root); err != nil {
		t.Fatal(err)
	}
	current, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Dir(root), root} {
		descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		owner, _, err := descriptor.Owner()
		if err != nil || owner == nil || !owner.Equals(current.User.Sid) {
			t.Fatal("created lock root does not belong to token user")
		}
	}
}
